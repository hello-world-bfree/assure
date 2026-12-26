package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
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

type unitEnv struct {
	environment
	python string
	tools  map[string]resolved
}

type runContext struct {
	root, top, ref, out, seed string
	scope                     adapterkit.Scope
	sel                       map[string][]string
	units                     map[string]unitEnv
}

type runner func(c runContext) (ev []evidence, env string, err error)

var runners = map[string]runner{
	"VER-TESTS-PASS":          runTests,
	"VER-FAIL-ON-BASE":        runFailOnBase,
	"VER-ROBUST-FUZZ":         runFuzz,
	"VER-MUTATION-CHANGED":    runMutation,
	"VER-COVERAGE-RESOLUTION": runCoverage,
}

const runUsage = "usage: assure-adapter-python run <objective> (--changed-from <ref> | --scope <file>) --out <dir>"

func runObjective(args []string, stdout, stderr io.Writer) int {
	ra, err := adapterkit.ParseRun(args)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "assure-adapter-python: %v\n", err)
		_, _ = fmt.Fprintln(stderr, runUsage)
		return 2
	}
	obj := ra.Objective
	fn, ok := runners[obj]
	if !ok {
		_, _ = fmt.Fprintf(stderr, "assure-adapter-python: objective %q is not implemented\n", obj)
		return 2
	}
	if obj == "VER-FAIL-ON-BASE" && ra.ChangedFrom == "" {
		_, _ = fmt.Fprintln(stderr, "assure-adapter-python: VER-FAIL-ON-BASE needs a base commit; use --changed-from, not --scope")
		return 2
	}
	resp, err := execute(fn, ra)
	if err == nil {
		err = json.NewEncoder(stdout).Encode(resp)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "assure-adapter-python: run %s: %v\n", obj, err)
		return 1
	}
	return 0
}

func environmentResponse(msg string) runResponse {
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
	c = runContext{root: realPath(wd), ref: ra.ChangedFrom, scope: ra.Scope, out: ra.Out, units: map[string]unitEnv{}}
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
	if len(c.sel) == 0 {
		unit, msg, err := defaultUnit(c.root, c.top)
		if err != nil || msg != "" {
			return c, resp, msg, err
		}
		c.sel[unit] = []string{}
	}
	if resp, env, err = c.resolveUnits(tools); err != nil || env != "" {
		return c, resp, env, err
	}
	c.seed, err = assureSeed(c.root)
	return c, resp, "", err
}

func execute(fn runner, ra adapterkit.RunArgs) (runResponse, error) {
	c, resp, env, err := newRunContext(ra, objectiveTools[ra.Objective])
	if err != nil {
		return runResponse{}, err
	}
	if env != "" {
		return environmentResponse(env), nil
	}
	if err := os.MkdirAll(c.out, 0o755); err != nil {
		return runResponse{}, err
	}
	resp.Evidence, env, err = fn(c)
	if err != nil {
		return runResponse{}, err
	}
	if env != "" {
		return environmentResponse(env), nil
	}
	return resp, nil
}

func selectedPaths(root string, ra adapterkit.RunArgs) ([]string, error) {
	if ra.Scope != nil {
		return ra.Scope.Paths(), nil
	}
	return adapterkit.ChangedPaths(root, ra.ChangedFrom)
}

// defaultUnit names the unit whose tools a run with no changed Python file reports: the manifest
// root's own unit, else the first pyproject.toml under the root.
func defaultUnit(root, top string) (string, string, error) {
	if unit, ok := unitOf(top, root); ok {
		return unit, "", nil
	}
	listed, err := adapterkit.GitPaths(root, "ls-files", "--cached", "--others", "--exclude-standard", "--", "pyproject.toml", "**/pyproject.toml")
	if err != nil {
		return "", "", err
	}
	if len(listed) == 0 {
		return "", "no pyproject.toml in the manifest root or under it; assure-adapter-python needs a uv project to report its tools", nil
	}
	slices.Sort(listed)
	return filepath.Dir(filepath.Join(root, filepath.FromSlash(listed[0]))), "", nil
}

func (c *runContext) resolveUnits(tools []string) (runResponse, string, error) {
	resp := runResponse{Protocol: 2, ToolVersions: map[string]string{}, PinnedBy: map[string]string{}}
	for _, unit := range slices.Sorted(maps.Keys(c.sel)) {
		env, msg, err := resolveEnvironment(c.top, unit)
		if err != nil || msg != "" {
			return runResponse{}, msg, err
		}
		rs, msg, err := resolveTools(c.top, env, tools)
		if err != nil || msg != "" {
			return runResponse{}, msg, err
		}
		u := unitEnv{environment: env, python: filepath.Join(env.venv, "bin", "python"), tools: map[string]resolved{}}
		version, err := adapterkit.ToolOutput(unit, u.python, "--version")
		if err != nil {
			return runResponse{}, "", err
		}
		record(resp.ToolVersions, "python", strings.TrimPrefix(version, "Python "))
		for _, r := range rs {
			u.tools[r.name] = r
			record(resp.ToolVersions, r.name, r.version)
			record(resp.PinnedBy, r.name, r.pinnedBy)
			if r.untracked && !slices.Contains(resp.Untracked, r.name) {
				resp.Untracked = append(resp.Untracked, r.name)
			}
		}
		c.units[unit] = u
	}
	slices.Sort(resp.Untracked)
	return resp, "", nil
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

func pytestArgs(seed, junit string) []string {
	return append([]string{"-m", "pytest", "-p", "no:cacheprovider", "--continue-on-collection-errors",
		"--junitxml=" + junit, "-o", "junit_family=xunit1", "-q"}, seedArgs(seed)...)
}

func (c runContext) pytest(dir, unit, junit, mapRoot, mapTop string, env []string, extra ...string) ([]adapterkit.XMLSuite, []byte, error) {
	args := append(pytestArgs(c.seed, junit), extra...)
	stdout, stderr, code, err := runToolEnv(dir, append([]string{"ASSURE_SEED=" + c.seed}, env...), c.units[unit].python, args...)
	if err != nil {
		return nil, nil, err
	}
	output := append(stdout, stderr...)
	switch code {
	case 0, 1, 2, 5:
	default:
		return nil, nil, fmt.Errorf("pytest in %s exited %d: %s", adapterkit.RelSlash(c.top, unit), code, adapterkit.CapText(output))
	}
	if code == 5 {
		return []adapterkit.XMLSuite{}, output, nil
	}
	r, err := readPytestReport(junit)
	if err != nil {
		return nil, nil, fmt.Errorf("pytest in %s exited %d without a readable report (%w): %s", adapterkit.RelSlash(c.top, unit), code, err, adapterkit.CapText(output))
	}
	suites := toJUnit(mapRoot, mapTop, dir, r)
	if code != 0 && !hasFailure(suites) {
		return nil, nil, fmt.Errorf("pytest in %s exited %d with no failing test or collection error in its report: %s", adapterkit.RelSlash(c.top, unit), code, adapterkit.CapText(output))
	}
	return suites, output, nil
}

func (c runContext) rerunUnit(unit, junit, rerunJUnit string, suites []adapterkit.XMLSuite) []adapterkit.XMLSuite {
	if !hasFailure(suites) {
		return suites
	}
	r, err := readPytestReport(junit)
	if err != nil {
		return suites
	}
	ids := nodeIDs(c.root, c.top, unit, r)
	var all []adapterkit.XMLCase
	var bounds []int
	for _, s := range suites {
		all = append(all, s.Cases...)
		bounds = append(bounds, len(all))
	}
	all = adapterkit.Rerun(all, func(failing []adapterkit.XMLCase) ([]adapterkit.XMLCase, error) {
		var args []string
		for _, f := range failing {
			nodes, ok := ids[caseKey{f.Classname, f.Name}]
			if !ok {
				return nil, fmt.Errorf("no pytest node id for %s %s", f.Classname, f.Name)
			}
			args = append(args, nodes...)
		}
		got, _, err := c.pytest(unit, unit, rerunJUnit, c.root, c.top, nil, args...)
		if err != nil {
			return nil, err
		}
		var cases []adapterkit.XMLCase
		for _, s := range got {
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
	tmp, err := os.MkdirTemp("", "assure-pytest-*")
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	suites := []adapterkit.XMLSuite{}
	for i, unit := range slices.Sorted(maps.Keys(c.sel)) {
		if len(c.sel[unit]) == 0 {
			continue
		}
		junit := filepath.Join(tmp, fmt.Sprintf("pytest-%d.xml", i))
		s, _, err := c.pytest(unit, unit, junit, c.root, c.top, nil)
		if err != nil {
			return nil, "", err
		}
		suites = append(suites, c.rerunUnit(unit, junit, filepath.Join(tmp, fmt.Sprintf("rerun-%d.xml", i)), s)...)
	}
	if err := writeJUnit(filepath.Join(c.out, "junit.xml"), suites); err != nil {
		return nil, "", err
	}
	return []evidence{{Type: "test.junit", Path: "junit.xml"}}, "", nil
}
