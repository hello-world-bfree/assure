package main

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"go/build"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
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

type environmentMessage struct {
	Message string `json:"message"`
}

type runner func(root string, args adapterkit.RunArgs, out string, sel map[string][]string, versions map[string]string) ([]evidence, error)

var runners = map[string]runner{
	"VER-TESTS-PASS":          runTests,
	"VER-MUTATION-CHANGED":    runMutation,
	"VER-FAIL-ON-BASE":        runFailOnBase,
	"VER-ROBUST-FUZZ":         runFuzz,
	"VER-COVERAGE-RESOLUTION": runCoverage,
}

func runObjective(args []string, stdout, stderr io.Writer) int {
	ra, err := adapterkit.ParseRun(args)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "assure-adapter-go: %v\n", err)
		_, _ = fmt.Fprintln(stderr, "usage: assure-adapter-go run <objective> (--changed-from <ref> | --scope <file>) --out <dir>")
		return 2
	}
	obj := ra.Objective
	fn, ok := runners[obj]
	if !ok {
		_, _ = fmt.Fprintf(stderr, "assure-adapter-go: objective %q is not implemented\n", obj)
		return 2
	}
	if obj == "VER-FAIL-ON-BASE" && ra.ChangedFrom == "" {
		_, _ = fmt.Fprintln(stderr, "assure-adapter-go: VER-FAIL-ON-BASE needs a base commit; use --changed-from, not --scope")
		return 2
	}
	resp, err := execute(fn, ra)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "assure-adapter-go: run %s: %v\n", obj, err)
		return 1
	}
	if err := json.NewEncoder(stdout).Encode(resp); err != nil {
		_, _ = fmt.Fprintf(stderr, "assure-adapter-go: %v\n", err)
		return 1
	}
	return 0
}

func execute(fn runner, ra adapterkit.RunArgs) (runResponse, error) {
	obj, out := ra.Objective, ra.Out
	root, err := os.Getwd()
	if err != nil {
		return runResponse{}, err
	}
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	if !onPath("go") {
		return environment("go is not on PATH; install the Go toolchain go.mod selects"), nil
	}
	v, err := adapterkit.ToolOutput(root, "go", "env", "GOVERSION")
	if err != nil {
		return runResponse{}, err
	}
	versions, pinnedBy, untracked, env, err := toolsFor(root, obj)
	if err != nil {
		return runResponse{}, err
	}
	if env != "" {
		return environment(env), nil
	}
	versions["go"] = v
	paths, err := selectedPaths(root, ra)
	if err != nil {
		return runResponse{}, err
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return runResponse{}, err
	}
	ev, err := fn(root, ra, out, selectPackages(root, paths), versions)
	if err != nil {
		return runResponse{}, err
	}
	return runResponse{Protocol: 2, Evidence: ev, ToolVersions: versions, PinnedBy: pinnedBy, Untracked: untracked}, nil
}

func selectedPaths(root string, ra adapterkit.RunArgs) ([]string, error) {
	if ra.Scope != nil {
		return ra.Scope.Paths(), nil
	}
	return adapterkit.ChangedPaths(root, ra.ChangedFrom)
}

func environment(msg string) runResponse {
	return runResponse{Protocol: 2, Evidence: []evidence{}, ToolVersions: map[string]string{}, PinnedBy: map[string]string{}, Environment: &environmentMessage{Message: msg}}
}

func ignoredByGo(p string) bool {
	for seg := range strings.SplitSeq(path.Dir(p), "/") {
		if seg == "testdata" || seg == "vendor" || (seg != "." && (strings.HasPrefix(seg, "_") || strings.HasPrefix(seg, "."))) {
			return true
		}
	}
	return false
}

func moduleOf(root, dir string) (string, bool) {
	for {
		if _, err := os.Stat(filepath.Join(root, dir, "go.mod")); err == nil {
			return dir, true
		}
		if dir == "." {
			return "", false
		}
		dir = path.Dir(dir)
	}
}

func hasPackage(dir string) bool {
	if _, err := build.Default.ImportDir(dir, 0); err != nil {
		if _, ok := errors.AsType[*build.NoGoError](err); ok {
			return false
		}
	}
	m, _ := filepath.Glob(filepath.Join(dir, "*.go"))
	return len(m) > 0
}

func selectPackages(root string, paths []string) map[string][]string {
	whole := map[string]bool{}
	pkgs := map[string]map[string]bool{}
	for _, p := range paths {
		dir := path.Dir(p)
		switch {
		case configFiles[path.Base(p)]:
			if mod, ok := moduleOf(root, dir); ok {
				whole[mod] = true
			}
		case strings.HasSuffix(p, ".go") && !ignoredByGo(p) && hasPackage(filepath.Join(root, dir)):
			if mod, ok := moduleOf(root, dir); ok {
				if pkgs[mod] == nil {
					pkgs[mod] = map[string]bool{}
				}
				rel := strings.TrimPrefix(strings.TrimPrefix(dir, mod), "/")
				pkgs[mod]["./"+path.Clean(rel)] = true
			}
		}
	}
	sel := map[string][]string{}
	for mod := range whole {
		sel[mod] = []string{"./..."}
	}
	for mod, set := range pkgs {
		if whole[mod] {
			continue
		}
		for p := range set {
			sel[mod] = append(sel[mod], p)
		}
		sort.Strings(sel[mod])
	}
	return sel
}

func modules(sel map[string][]string) []string {
	mods := make([]string, 0, len(sel))
	for m := range sel {
		mods = append(mods, m)
	}
	sort.Strings(mods)
	return mods
}

func runTool(dir, name string, args ...string) (stdout, stderr []byte, code int, err error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	var o, e bytes.Buffer
	cmd.Stdout, cmd.Stderr = &o, &e
	err = cmd.Run()
	if ee, ok := errors.AsType[*exec.ExitError](err); ok {
		return o.Bytes(), e.Bytes(), ee.ExitCode(), nil
	}
	return o.Bytes(), e.Bytes(), 0, err
}

func shuffleSeeds(events []event) map[string]string {
	seeds := map[string]string{}
	for _, e := range events {
		if seed, ok := strings.CutPrefix(e.Output, "-test.shuffle "); ok && e.Test == "" {
			seeds[e.Package] = strings.TrimSpace(seed)
		}
	}
	return seeds
}

func rerunPackage(dir, pkg, seed string, failing []adapterkit.XMLCase) ([]adapterkit.XMLCase, error) {
	if seed == "" {
		return nil, fmt.Errorf("no shuffle seed for %s", pkg)
	}
	var names []string
	for _, c := range failing {
		top, _, _ := strings.Cut(c.Name, "/")
		if q := regexp.QuoteMeta(top); !slices.Contains(names, q) {
			names = append(names, q)
		}
	}
	stdout, _, _, err := runTool(dir, "go", "test", "-race", "-short", "-json", "-count=1", "-shuffle="+seed, "-run", "^("+strings.Join(names, "|")+")$", pkg)
	if err != nil {
		return nil, err
	}
	for _, s := range toJUnit(parseEvents(stdout)).Suites {
		if s.Name == pkg {
			return s.Cases, nil
		}
	}
	return nil, fmt.Errorf("rerun of %s reported no results", pkg)
}

func runTests(root string, _ adapterkit.RunArgs, out string, sel map[string][]string, _ map[string]string) ([]evidence, error) {
	suites := adapterkit.XMLSuites{Suites: []adapterkit.XMLSuite{}}
	for _, mod := range modules(sel) {
		args := append([]string{"test", "-race", "-shuffle=on", "-short", "-json"}, sel[mod]...)
		stdout, stderr, code, err := runTool(filepath.Join(root, mod), "go", args...)
		if err != nil {
			return nil, err
		}
		events := parseEvents(stdout)
		if code != 0 && len(events) == 0 {
			suites.Suites = append(suites.Suites, errorSuite("module "+mod, adapterkit.CapText(stderr)))
			continue
		}
		seeds := shuffleSeeds(events)
		for _, s := range toJUnit(events).Suites {
			s.Cases = adapterkit.Rerun(s.Cases, func(failing []adapterkit.XMLCase) ([]adapterkit.XMLCase, error) {
				return rerunPackage(filepath.Join(root, mod), s.Name, seeds[s.Name], failing)
			})
			suites.Suites = append(suites.Suites, s)
		}
	}
	data, err := xml.MarshalIndent(suites, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(out, "junit.xml"), append([]byte(xml.Header), data...), 0o644); err != nil {
		return nil, err
	}
	return []evidence{{Type: "test.junit", Path: "junit.xml"}}, nil
}
