package main

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/hello-world-bfree/assure/internal/adapterkit"
)

type evidence struct {
	Type string `json:"type"`
	Path string `json:"path"`
}

type runResponse struct {
	Protocol     int                 `json:"protocol"`
	Evidence     []evidence          `json:"evidence"`
	ToolVersions map[string]string   `json:"tool_versions"`
	PinnedBy     map[string]string   `json:"pinned_by"`
	Untracked    []string            `json:"untracked,omitempty"`
	Environment  *environmentMessage `json:"environment,omitempty"`
}

type runContext struct {
	root, top, ref, out string
	scope               adapterkit.Scope
	sel                 map[string][]string
	tools               map[string]map[string]resolved
}

type runner func(c runContext) (ev []evidence, env string, err error)

var runners = map[string]runner{
	"VER-TESTS-PASS":          runTests,
	"VER-MUTATION-CHANGED":    runMutation,
	"VER-FAIL-ON-BASE":        runFailOnBase,
	"VER-ROBUST-FUZZ":         runFuzz,
	"VER-COVERAGE-RESOLUTION": runCoverage,
}

const runUsage = "usage: assure-adapter-typescript run <objective> (--changed-from <ref> | --scope <file>) --out <dir>"

func runObjective(args []string, stdout, stderr io.Writer) int {
	ra, err := adapterkit.ParseRun(args)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "assure-adapter-typescript: %v\n", err)
		_, _ = fmt.Fprintln(stderr, runUsage)
		return 2
	}
	obj := ra.Objective
	fn, ok := runners[obj]
	if !ok {
		_, _ = fmt.Fprintf(stderr, "assure-adapter-typescript: objective %q is not implemented\n", obj)
		return 2
	}
	if obj == "VER-FAIL-ON-BASE" && ra.ChangedFrom == "" {
		_, _ = fmt.Fprintln(stderr, "assure-adapter-typescript: VER-FAIL-ON-BASE needs a base commit; use --changed-from, not --scope")
		return 2
	}
	resp, err := execute(fn, ra)
	if err == nil {
		err = json.NewEncoder(stdout).Encode(resp)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "assure-adapter-typescript: run %s: %v\n", obj, err)
		return 1
	}
	return 0
}

func environment(msg string) runResponse {
	return runResponse{Protocol: 2, Evidence: []evidence{}, ToolVersions: map[string]string{}, PinnedBy: map[string]string{}, Environment: &environmentMessage{Message: msg}}
}

func record(m map[string]string, k, v string) {
	old, ok := m[k]
	if !ok {
		m[k] = v
	} else if !slices.Contains(strings.Split(old, ", "), v) {
		m[k] = old + ", " + v
	}
}

// newRunContext selects the units ra covers and resolves the tools of each. env is the reason the
// environment cannot run them.
func newRunContext(ra adapterkit.RunArgs, tools []string) (c runContext, resp runResponse, env string, err error) {
	wd, err := os.Getwd()
	if err != nil {
		return c, resp, "", err
	}
	c = runContext{root: realPath(wd), ref: ra.ChangedFrom, scope: ra.Scope, out: ra.Out, tools: map[string]map[string]resolved{}}
	if !onPath("node") {
		return c, resp, "node is not on PATH; install the Node version the repository's CI uses", nil
	}
	nodeVersion, err := adapterkit.ToolOutput(c.root, "node", "--version")
	if err != nil {
		return c, resp, "", err
	}
	top, err := adapterkit.ToolOutput(c.root, "git", "rev-parse", "--show-toplevel")
	if err != nil {
		return c, resp, "", err
	}
	c.top = realPath(top)
	paths, err := selectedPaths(c.root, ra)
	if err != nil {
		return c, resp, "", err
	}
	if c.sel, env, err = selectUnits(c.root, c.top, paths); err != nil || env != "" {
		return c, resp, env, err
	}
	if resp, env, err = c.resolveUnits(tools); err != nil || env != "" {
		return c, resp, env, err
	}
	resp.ToolVersions["node"] = nodeVersion
	return c, resp, "", nil
}

func execute(fn runner, ra adapterkit.RunArgs) (runResponse, error) {
	c, resp, env, err := newRunContext(ra, objectiveTools[ra.Objective])
	if err != nil {
		return runResponse{}, err
	}
	if env != "" {
		return environment(env), nil
	}
	if err := os.MkdirAll(c.out, 0o755); err != nil {
		return runResponse{}, err
	}
	resp.Evidence, env, err = fn(c)
	if err != nil {
		return runResponse{}, err
	}
	if env != "" {
		return environment(env), nil
	}
	return resp, nil
}

func selectedPaths(root string, ra adapterkit.RunArgs) ([]string, error) {
	if ra.Scope != nil {
		return ra.Scope.Paths(), nil
	}
	return adapterkit.ChangedPaths(root, ra.ChangedFrom)
}

func (c *runContext) resolveUnits(tools []string) (runResponse, string, error) {
	resp := runResponse{Protocol: 2, ToolVersions: map[string]string{}, PinnedBy: map[string]string{}}
	for _, unit := range slices.Sorted(maps.Keys(c.sel)) {
		rs, env, err := resolveTools(c.top, unit, tools)
		if err != nil || env != "" {
			return runResponse{}, env, err
		}
		c.tools[unit] = map[string]resolved{}
		for _, r := range rs {
			c.tools[unit][r.name] = r
			record(resp.ToolVersions, r.name, r.version)
			record(resp.PinnedBy, r.name, r.pinnedBy)
			if r.untracked && !slices.Contains(resp.Untracked, r.name) {
				resp.Untracked = append(resp.Untracked, r.name)
			}
		}
	}
	slices.Sort(resp.Untracked)
	return resp, "", nil
}

func onPath(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

func runTool(dir, name string, args ...string) (stdout, stderr []byte, code int, err error) {
	return runToolEnv(dir, nil, name, args...)
}

func runToolEnv(dir string, env []string, name string, args ...string) (stdout, stderr []byte, code int, err error) {
	cmd := exec.CommandContext(context.Background(), name, args...)
	cmd.Dir = dir
	if env != nil {
		cmd.Env = append(os.Environ(), env...)
	}
	var o, e bytes.Buffer
	cmd.Stdout, cmd.Stderr = &o, &e
	err = cmd.Run()
	if ee, ok := errors.AsType[*exec.ExitError](err); ok {
		return o.Bytes(), e.Bytes(), ee.ExitCode(), nil
	}
	return o.Bytes(), e.Bytes(), 0, err
}

func absFiles(root string, files []string) []string {
	out := make([]string, 0, len(files))
	for _, f := range files {
		out = append(out, filepath.Join(root, filepath.FromSlash(f)))
	}
	return out
}

func (c runContext) rerunUnit(unit, seed, report string, suites []adapterkit.XMLSuite) []adapterkit.XMLSuite {
	if !hasFailure(suites) {
		return suites
	}
	var all []adapterkit.XMLCase
	var bounds []int
	for _, s := range suites {
		all = append(all, s.Cases...)
		bounds = append(bounds, len(all))
	}
	all = adapterkit.Rerun(all, func(failing []adapterkit.XMLCase) ([]adapterkit.XMLCase, error) {
		var files, names []string
		for _, f := range failing {
			files = append(files, filepath.Join(c.root, filepath.FromSlash(f.Classname)))
			names = append(names, regexp.QuoteMeta(f.Name))
		}
		slices.Sort(files)
		_ = os.Remove(report)
		args := append([]string{"run", "--sequence.shuffle", "--reporter=json", "--outputFile=" + report, "-t", "^(?:" + strings.Join(names, "|") + ")$"}, slices.Compact(files)...)
		stdout, stderr, code, err := runToolEnv(unit, []string{"ASSURE_SEED=" + seed}, c.tools[unit]["vitest"].bin, args...)
		if err != nil {
			return nil, err
		}
		r, err := readVitestReport(report)
		if err != nil {
			return nil, fmt.Errorf("vitest rerun in %s exited %d without a readable report (%w): %s", adapterkit.RelSlash(c.top, unit), code, err, adapterkit.CapText(append(stdout, stderr...)))
		}
		var cases []adapterkit.XMLCase
		for _, s := range toJUnit(c.root, r) {
			cases = append(cases, s.Cases...)
		}
		return cases, nil
	})
	out := slices.Clone(suites)
	start := 0
	for i, end := range bounds {
		out[i].Cases = all[start:end]
		start = end
	}
	return out
}

func runTests(c runContext) ([]evidence, string, error) {
	tmp, err := os.MkdirTemp("", "assure-vitest-*")
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	seed, err := assureSeed(c.root)
	if err != nil {
		return nil, "", err
	}
	suites := adapterkit.XMLSuites{Suites: []adapterkit.XMLSuite{}}
	for i, unit := range slices.Sorted(maps.Keys(c.sel)) {
		if len(c.sel[unit]) == 0 {
			continue
		}
		report := filepath.Join(tmp, fmt.Sprintf("vitest-%d.json", i))
		args := append([]string{"related", "--run", "--passWithNoTests", "--sequence.shuffle", "--reporter=json", "--outputFile=" + report}, absFiles(c.root, c.sel[unit])...)
		stdout, stderr, code, err := runToolEnv(unit, []string{"ASSURE_SEED=" + seed}, c.tools[unit]["vitest"].bin, args...)
		if err != nil {
			return nil, "", err
		}
		first := vitestSuites(c.root, adapterkit.RelSlash(c.top, unit), report, append(stdout, stderr...), code)
		suites.Suites = append(suites.Suites, c.rerunUnit(unit, seed, filepath.Join(tmp, fmt.Sprintf("rerun-%d.json", i)), first)...)
	}
	data, err := xml.MarshalIndent(suites, "", "  ")
	if err != nil {
		return nil, "", err
	}
	if err := os.WriteFile(filepath.Join(c.out, "junit.xml"), append([]byte(xml.Header), data...), 0o644); err != nil {
		return nil, "", err
	}
	return []evidence{{Type: "test.junit", Path: "junit.xml"}}, "", nil
}
