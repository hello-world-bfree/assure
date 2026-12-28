package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hello-world-bfree/assure/internal/adapterkit"
	"github.com/hello-world-bfree/assure/internal/adapterproto"
	"github.com/hello-world-bfree/assure/schemas"
)

// asAdapter makes TestMain run this binary as the adapter. A campaign needs its own process, because
// several run at once, each with its own directory and environment.
const asAdapter = "ASSURE_TEST_AS_ADAPTER"

// roundingPy's rare holds for one value in 4,096 and not for 0. Hypothesis tries the integer
// literals it finds in source files, so the bug must not be one.
const roundingPy = `def rare(n):
    return (n * 2654435761 + 2**31) % 2**32 < 2**20


def beside(n):
    return n + 1
`

// rareLine is the line of roundingPy that only a call to rare runs.
const rareLine = 2

const recordPy = `import os
import tempfile

counted = {}
tempfile.mkdtemp()  # A killed test never deletes its temporary files.


def record(name, value):
    with open(os.path.join(os.environ["RECORD"], name), "a") as f:
        f.write(str(value) + "\n")


def process(name):
    """Numbers the processes that call it, from 1. Without a coverage cache, 1 is discovery."""
    if name not in counted:
        record(name + ".processes", "x")
        with open(os.path.join(os.environ["RECORD"], name + ".processes")) as f:
            counted[name] = len(f.readlines())
    return counted[name]


def draw(name, value):
    record("%s.%d" % (name, process(name)), value)
`

const pyImports = `import functools
import os
import sys
import time

import pytest
from hypothesis import given, settings, strategies as st, target
from hypothesis.stateful import RuleBasedStateMachine, rule

from record import draw, process, record
from src.stages.rounding import beside, rare

numbers = st.integers(0, 10**9)


`

func pyUnit(prefix string, tests map[string]string) map[string]string {
	files := map[string]string{
		prefix + "src/__init__.py": "", prefix + "src/stages/__init__.py": "",
		prefix + "src/stages/rounding.py": roundingPy, prefix + "tests/record.py": recordPy,
	}
	for name, src := range tests {
		files[prefix+name] = src
	}
	return files
}

type campaignFixture struct{ root, venv string }

// newCampaignFixture commits a repository that uses the synced project's lock and virtualenv, as
// realPyRepo does, but without changing this process's directory or environment.
func newCampaignFixture(t *testing.T, units []string, addopts string, files map[string]string) campaignFixture {
	t.Helper()
	proj := syncedProject(t)
	files = maps.Clone(files)
	files[".gitignore"] = "*.ignored\n"
	for _, unit := range units {
		for _, name := range []string{"pyproject.toml", "uv.lock"} {
			data, err := os.ReadFile(filepath.Join(proj, name))
			if err != nil {
				t.Fatal(err)
			}
			files[unit+name] = string(data)
		}
		if addopts != "" {
			files[unit+"pyproject.toml"] += "addopts = " + strconv.Quote(addopts) + "\n"
		}
	}
	root := realTempDir(t)
	writeTree(t, root, files)
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, {"commit", "-q", "-m", "base"}} {
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir = root
		// Discovery's seed comes from HEAD, so the commit must not depend on the time.
		cmd.Env = append(cleanEnv(), "GIT_AUTHOR_DATE=1700000000 +0000", "GIT_COMMITTER_DATE=1700000000 +0000")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return campaignFixture{root: root, venv: filepath.Join(proj, ".venv")}
}

func cleanEnv() []string {
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		return strings.HasPrefix(kv, "HYPOTHESIS_") || strings.HasPrefix(kv, "PYTEST_") || strings.HasPrefix(kv, "PYTHON") || strings.HasPrefix(kv, "CI=")
	})
	return append(env, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
}

// altered makes a virtualenv of symlinks into the shared one, so that a test can hide or change a
// package without affecting the others. alter gets each entry of site-packages and reports whether
// it has dealt with it.
func (f campaignFixture) altered(t *testing.T, alter func(src, dst string) bool) campaignFixture {
	t.Helper()
	site, err := sitePackages(f.venv)
	if err != nil {
		t.Fatal(err)
	}
	venv := filepath.Join(realTempDir(t), "venv")
	rel, err := filepath.Rel(f.venv, site)
	if err != nil {
		t.Fatal(err)
	}
	link := func(src, dst string) {
		if err := os.Symlink(src, dst); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(venv, rel), 0o755); err != nil {
		t.Fatal(err)
	}
	link(filepath.Join(f.venv, "bin"), filepath.Join(venv, "bin"))
	link(filepath.Join(f.venv, "pyvenv.cfg"), filepath.Join(venv, "pyvenv.cfg"))
	entries, err := os.ReadDir(site)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		src, dst := filepath.Join(site, e.Name()), filepath.Join(venv, rel, e.Name())
		switch {
		case alter(src, dst):
		case strings.HasSuffix(src, ".dist-info"):
			// The adapter reads versions only from real directories.
			if err := os.CopyFS(dst, os.DirFS(src)); err != nil {
				t.Fatal(err)
			}
		default:
			link(src, dst)
		}
	}
	f.venv = venv
	return f
}

type campaignCall struct {
	campaignFixture
	scope           adapterkit.Scope
	crashers, cache string
	record          string
	budget          time.Duration
	seed            uint64
	env             []string
}

var scopedRare = adapterkit.Scope{{Path: "src/stages/rounding.py", Ranges: [][2]int{{rareLine, rareLine}}}}

// command prepares the adapter process. tmp is its private temporary directory.
func (c campaignCall) command(t *testing.T) (cmd *exec.Cmd, tmp string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	scope := filepath.Join(t.TempDir(), "scope.json")
	data, err := json.Marshal(c.scope)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(scope, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if c.crashers == "" {
		c.crashers = filepath.Join(t.TempDir(), "crashers")
	}
	if c.record == "" {
		c.record = t.TempDir()
	}
	args := []string{"campaign", "--scope", scope, "--budget", c.budget.String(), "--seed", strconv.FormatUint(c.seed, 10),
		"--out", filepath.Join(t.TempDir(), "out"), "--crashers", c.crashers}
	if c.cache != "" {
		args = append(args, "--coverage-cache", c.cache)
	}
	tmp = t.TempDir()
	cmd = exec.CommandContext(t.Context(), exe, args...)
	cmd.Dir = c.root
	cmd.Env = append(append(cleanEnv(), asAdapter+"=1", "TMPDIR="+tmp, "RECORD="+c.record, "UV_PROJECT_ENVIRONMENT="+c.venv), c.env...)
	return cmd, tmp
}

// campaignSlots bounds the campaigns that run at once. More would compete for processors, and a
// starved round completes fewer runs than its share allows.
var campaignSlots = make(chan struct{}, 8)

func holdCampaignSlot() (release func()) {
	campaignSlots <- struct{}{}
	return func() { <-campaignSlots }
}

// run checks, for every campaign, that it stays in its budget, prints a valid response, and leaves
// the work tree, the virtualenv and the temporary directory as they were.
func (c campaignCall) run(t *testing.T) campaignResult {
	t.Helper()
	defer holdCampaignSlot()()
	cmd, tmp := c.command(t)
	tree, venv := treeState(t, c.root), venvState(t, c.venv)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	start := time.Now()
	if err := cmd.Run(); err != nil {
		t.Fatalf("campaign: %v\n%s", err, stderr.String())
	}
	took := time.Since(start)
	t.Logf("campaign took %s of its %s budget\n%s", took.Round(time.Millisecond), c.budget, stdout.String())
	if took > c.budget+10*time.Second {
		t.Errorf("the campaign ran %s past its budget", took-c.budget)
	}
	if left, err := os.ReadDir(tmp); err != nil || len(left) > 0 {
		t.Errorf("the campaign left %v in the temporary directory (%v)", left, err)
	}
	wantSameState(t, "work tree", tree, treeState(t, c.root))
	wantSameState(t, "virtualenv", venv, venvState(t, c.venv))
	return decodeCampaign(t, stdout.Bytes())
}

func wantSameState(t *testing.T, what, before, after string) {
	t.Helper()
	if before == after {
		return
	}
	old := strings.Split(before, "\n")
	for _, l := range strings.Split(after, "\n") {
		if !slices.Contains(old, l) {
			t.Errorf("the campaign changed the %s: %s", what, l)
			return
		}
	}
	t.Errorf("the campaign deleted files from the %s", what)
}

// treeState is git's view of the repository, and every file outside .git with its mode and content.
func treeState(t *testing.T, dir string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", "status", "--porcelain", "--ignored", "-uall")
	cmd.Dir, cmd.Env = dir, cleanEnv()
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(out) + filesState(t, dir, func(p string, info fs.FileInfo) string {
		if !info.Mode().IsRegular() {
			return ""
		}
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%q", data)
	})
}

func venvState(t *testing.T, dir string) string {
	t.Helper()
	// Go does not follow the symlinks of an altered virtualenv; the shared one is checked by the others.
	return filesState(t, dir, func(_ string, info fs.FileInfo) string {
		return fmt.Sprintf("%d %d", info.Size(), info.ModTime().UnixNano())
	})
}

func filesState(t *testing.T, dir string, detail func(string, fs.FileInfo) string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.IsDir() && e.Name() == ".git" {
			return fs.SkipDir
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		fmt.Fprintf(&b, "%s %s %s\n", info.Mode(), p, detail(p, info))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

type campaignResult struct {
	adapterproto.Campaign
	targets  map[string]adapterproto.CampaignTarget
	crashers map[string]adapterproto.Crasher
}

// decodeCampaign applies the checks assure itself makes of a response, and keys its entries by path
// and name.
func decodeCampaign(t *testing.T, raw []byte) campaignResult {
	t.Helper()
	if vs, err := schemas.Validate(schemas.AdapterCampaign, raw); err != nil || len(vs) > 0 {
		t.Fatalf("campaign response invalid: %v %v\n%s", err, vs, raw)
	}
	res := campaignResult{targets: map[string]adapterproto.CampaignTarget{}, crashers: map[string]adapterproto.Crasher{}}
	if err := json.Unmarshal(raw, &res.Campaign); err != nil {
		t.Fatal(err)
	}
	for _, x := range res.Targets {
		k := x.Path + "::" + x.Name
		if _, dup := res.targets[k]; dup {
			t.Fatalf("target %s is listed twice; assure rejects such a response", k)
		}
		res.targets[k] = x
	}
	for _, x := range res.Crashers {
		k := x.Path + "::" + x.Target
		if _, dup := res.crashers[k]; dup {
			t.Fatalf("%s has two crashers; a target stops at its first failure", k)
		}
		if res.targets[k].Status != "ran" {
			t.Fatalf("crasher for %s, whose target entry is %+v; assure rejects a crasher whose target did not run", k, res.targets[k])
		}
		res.crashers[k] = x
	}
	return res
}

func (r campaignResult) wantTargets(t *testing.T, want map[string]string) {
	t.Helper()
	got := map[string]string{}
	for k, x := range r.targets {
		got[k] = x.Status
	}
	if !maps.Equal(got, want) {
		t.Fatalf("targets %v\nwant %v", got, want)
	}
}

func (r campaignResult) wantReason(t *testing.T, target string, words ...string) {
	t.Helper()
	for _, w := range words {
		if x := r.targets[target]; !strings.Contains(x.Reason, w) {
			t.Errorf("%s: reason %q does not mention %q", target, x.Reason, w)
		}
	}
}

func wantNoFiles(t *testing.T, dir, why string) {
	t.Helper()
	if files, err := os.ReadDir(dir); err == nil && len(files) > 0 {
		t.Errorf("%s holds %v although %s", dir, files, why)
	}
}

// drawn returns the values a property recorded, one list for each process that ran it.
func drawn(t *testing.T, dir, name string) [][]string {
	t.Helper()
	var out [][]string
	for i := 1; ; i++ {
		data, err := os.ReadFile(filepath.Join(dir, fmt.Sprintf("%s.%d", name, i)))
		if errors.Is(err, fs.ErrNotExist) {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, strings.Fields(string(data)))
	}
}

// Properties that use up their share. The one killed while shrinking is a crasher; the one killed
// while passing is not, although its database holds the examples target() made Hypothesis save.
const passingPy = pyImports + `from src.pipeline import run


@given(numbers)
def test_passing(n):
    draw("passing", n)
    run(n)


@settings(max_examples=7)
@given(numbers)
def test_own_settings(n):
    draw("own", n)
    rare(n)


@given(numbers)
def test_slow(n):
    rare(n)
    if process("slow") > 1:
        time.sleep(3600)


@given(numbers)
def test_killed_passing(n):
    rare(n)
    target(float(n))
    if process("killed") == 2:
        draw("killed", n)
        time.sleep(0.2)


@given(st.lists(numbers, min_size=8, max_size=20))
def test_killed_shrinking(ns):
    rare(ns[0])
    if process("shrinking") > 1:
        if process("shrinking") == 2:
            time.sleep(1)
        raise ValueError(ns)


@given(numbers)
def test_beside(n):
    beside(n)


def test_example():
    record("example", rare(1))
`

const pipelineFile = "tests/test_pipeline.py::"

func TestCampaignSpendsEachShare(t *testing.T) {
	if os.Getenv("ASSURE_SKIP_TIMED") != "" {
		t.Skip("ASSURE_SKIP_TIMED is set: a slow machine leaves the last target less than its 5 s share")
	}
	t.Parallel()
	f := newCampaignFixture(t, []string{""}, "", pyUnit("", map[string]string{
		"src/pipeline.py":        "from src.stages.rounding import rare\n\n\ndef run(n):\n    return rare(n)\n",
		"tests/test_pipeline.py": passingPy,
	}))
	rec := t.TempDir()
	got := campaignCall{campaignFixture: f, scope: scopedRare, record: rec, budget: 33 * time.Second, seed: 7}.run(t)
	got.wantTargets(t, map[string]string{
		pipelineFile + "test_passing": "ran", pipelineFile + "test_own_settings": "ran", pipelineFile + "test_slow": "not-run",
		pipelineFile + "test_killed_passing": "not-run", pipelineFile + "test_killed_shrinking": "ran",
	})
	checkFoundByCoverage(t, got)
	if _, err := os.Stat(filepath.Join(rec, "example")); err == nil {
		t.Error("the campaign ran test_example, which is not a property")
	}
	checkTally(t, got.targets[pipelineFile+"test_passing"], drawn(t, rec, "passing"), func(sizes []int) error {
		if sizes[0] != 100 {
			return errors.New("the first round uses Hypothesis's default of 100 examples")
		}
		return nil
	})
	checkTally(t, got.targets[pipelineFile+"test_own_settings"], drawn(t, rec, "own"), func(sizes []int) error {
		if len(sizes) < 3 || slices.Max(sizes) != 7 || slices.Min(sizes) != 7 {
			return errors.New("the property's own max_examples is 7 in every round, and it gets more rounds instead")
		}
		return nil
	})
	got.wantReason(t, pipelineFile+"test_slow", "longer than its share")
	got.wantReason(t, pipelineFile+"test_killed_passing", "longer than its share")
	if len(readFile(t, filepath.Join(rec, "killed.2"))) == 0 {
		t.Error("test_killed_passing did not run in a round, so its missing crasher shows nothing")
	}
	checkKilledWhileShrinking(t, got)
}

func checkFoundByCoverage(t *testing.T, got campaignResult) {
	t.Helper()
	for name, x := range got.targets {
		if x.FoundBy != "coverage" {
			t.Errorf("%s: found by %q", name, x.FoundBy)
		}
	}
	for _, tool := range []string{"python", "pytest", "hypothesis", "coverage", "pytest-cov"} {
		if got.ToolVersions[tool] == "" || tool != "python" && got.PinnedBy[tool] != "uv.lock" {
			t.Errorf("%s: version %q pinned by %q", tool, got.ToolVersions[tool], got.PinnedBy[tool])
		}
	}
}

func checkKilledWhileShrinking(t *testing.T, got campaignResult) {
	t.Helper()
	const target = pipelineFile + "test_killed_shrinking"
	x := got.targets[target]
	c, ok := got.crashers[target]
	if len(got.crashers) != 1 || !ok {
		t.Fatalf("crashers %v, want only test_killed_shrinking", slices.Sorted(maps.Keys(got.crashers)))
	}
	if x.Runs < 1 || !c.Reproduced || c.File == "" || c.Note == "" || !strings.Contains(c.Counterexample, "ValueError: [") {
		t.Errorf("%+v\n%+v; the example saved before the kill is replayed, and the note says it may not be the smallest", x, c)
	}
}

func readFile(t *testing.T, file string) string {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// checkTally compares a report with the inputs the property itself recorded, by process.
func checkTally(t *testing.T, x adapterproto.CampaignTarget, processes [][]string, sizesOK func([]int) error) {
	t.Helper()
	if len(processes) < 3 {
		t.Fatalf("%s ran in %d processes, want discovery and at least two rounds", x.Name, len(processes))
	}
	rounds := processes[1:]
	// The last round is killed when the share ends, and may have recorded all its inputs by then.
	if x.Runs != len(rounds) && x.Runs != len(rounds)-1 || x.Inputs == nil {
		t.Fatalf("%s: got %+v; it started %d rounds", x.Name, x, len(rounds))
	}
	var sizes []int
	sum := int64(0)
	for _, r := range rounds[:x.Runs] {
		sizes = append(sizes, len(r))
		sum += int64(len(r))
	}
	if *x.Inputs != sum {
		t.Errorf("%s: reported %d inputs in %d runs; the property ran %v", x.Name, *x.Inputs, x.Runs, sizes)
	}
	if err := sizesOK(sizes); err != nil {
		t.Errorf("%s: rounds of %v: %v", x.Name, sizes, err)
	}
	if x.Seconds < 4 || x.Seconds > 12 {
		t.Errorf("%s ran for %.1fs; its share is 5 to 7 seconds", x.Name, x.Seconds)
	}
}

const crashingPy = pyImports + `class TestRare:
    @given(numbers)
    def test_method(self, n):
        if rare(n):
            raise ValueError("rare value")


@pytest.mark.parametrize("k", ["plain", "it's|a [b]::c"])
@given(n=numbers)
def test_param(k, n):
    assert k == "plain" or not rare(n)


class Machine(RuleBasedStateMachine):
    @rule(n=numbers)
    def step(self, n):
        rare(n)
        assert process("machine") == 1 or n < 1000


TestMachine = Machine.TestCase


@settings(database=None)
@given(numbers)
def test_unsaved(n):
    assert not rare(n)


@given(numbers)
def test_abort(n):
    if rare(n):
        os.abort()


@pytest.mark.parametrize("k", ["a", "b"])
@given(n=numbers)
def test_exit(k, n):
    if k == "b" and rare(n):
        os._exit(3)


@given(numbers)
def test_interrupt(n):
    if rare(n):
        raise KeyboardInterrupt


@given(numbers)
def test_flaky(n):
    rare(n)
    if process("flaky") == 2:
        raise ValueError(n)
    # The replay must try only the saved 0. Any other input would fail for another reason.
    assert process("flaky") == 1 or n == 0
`

const settledPy = pyImports + `@given(numbers)
def test_red(n):
    rare(n)
    assert n < 0, "always red"


@given(numbers)
def test_skips(n):
    rare(n)
    pytest.skip("needs a database")


@pytest.mark.xfail
@given(numbers)
def test_xfail(n):
    rare(n)
    assert n < 0


@pytest.fixture
def service():
    if process("service") > 1:
        raise RuntimeError("service is down")


@given(n=numbers)
def test_setup(service, n):
    rare(n)
`

const (
	quotedUnit   = "it's a unit/"
	crashingFile = quotedUnit + "tests/test_crash.py::"
	settledFile  = "plain/tests/test_settled.py::"
)

func TestCampaignFindsCrashers(t *testing.T) {
	t.Parallel()
	files := pyUnit(quotedUnit, map[string]string{"tests/test_crash.py": crashingPy})
	maps.Copy(files, pyUnit("plain/", map[string]string{
		"tests/test_settled.py": settledPy,
		"tests/test_broken.py":  "from hypothesis import given\n\nimport module_that_does_not_exist\n",
		"tests/test_other.py":   "import another_module_that_does_not_exist\n",
	}))
	f := newCampaignFixture(t, []string{quotedUnit, "plain/"}, "", files)
	crashers := filepath.Join(realTempDir(t), "it's a dir")
	relative, err := filepath.Rel(f.root, crashers)
	if err != nil {
		t.Fatal(err)
	}
	writeTree(t, crashers, map[string]string{"earlier/examples/a": "kept"})
	cache := filepath.Join(t.TempDir(), "coverage")
	var scope adapterkit.Scope
	for _, unit := range []string{quotedUnit, "plain/"} {
		scope = append(scope, adapterkit.ScopeEntry{Path: unit + scopedRare[0].Path, Ranges: scopedRare[0].Ranges})
	}
	// CI makes Hypothesis load a profile with no database and one fixed seed.
	got := campaignCall{campaignFixture: f, scope: scope, crashers: relative, cache: cache, budget: 5 * time.Minute, seed: 7, env: []string{"CI=true"}}.run(t)
	got.wantTargets(t, map[string]string{
		crashingFile + "TestRare::test_method": "ran", crashingFile + "test_param": "ran", crashingFile + "TestMachine::runTest": "ran",
		crashingFile + "test_unsaved": "ran", crashingFile + "test_abort": "ran", crashingFile + "test_flaky": "ran",
		crashingFile + "test_exit": "ran", crashingFile + "test_interrupt": "ran",
		settledFile + "test_red": "failing", settledFile + "test_skips": "not-run", settledFile + "test_xfail": "not-run", settledFile + "test_setup": "not-run",
		"plain/tests/test_broken.py::(collection)": "not-run",
	})
	checkSettled(t, got)
	if files, err := filepath.Glob(filepath.Join(cache, "*")); err != nil || len(files) != 1 || strings.Contains(readFile(t, files[0]), "plain") {
		t.Errorf("cached %v (%v); only the unit whose every test file collects was measured completely", files, err)
	}
	if want := slices.DeleteFunc(slices.Sorted(maps.Keys(got.targets)), func(k string) bool { return got.targets[k].Status != "ran" }); !slices.Equal(slices.Sorted(maps.Keys(got.crashers)), want) {
		t.Fatalf("crashers for %v, want %v", slices.Sorted(maps.Keys(got.crashers)), want)
	}
	if readFile(t, filepath.Join(crashers, "earlier/examples/a")) != "kept" {
		t.Error("the campaign changed a crasher that an earlier one saved")
	}
	if !slices.ContainsFunc(got.Targets, func(x adapterproto.CampaignTarget) bool {
		return x.Inputs != nil && *x.Inputs > 500*int64(x.Runs)
	}) {
		t.Error("no target averaged over 500 inputs a round; rounds after the first 100 examples grow to fill the share")
	}
	checkNotReproduced(t, got)
	if c := got.crashers[crashingFile+"test_param"]; !strings.Contains(c.Counterexample, "it's|a [b]::c") || !strings.Contains(c.Reproduce, "test_param[it") {
		t.Errorf("test_param: %+v; both name the parameter that fails", c)
	}
	for _, name := range []string{"TestRare::test_method", "test_param", "TestMachine::runTest"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkReproduced(t, f, crashers, got.crashers[crashingFile+name])
		})
	}
}

func checkSettled(t *testing.T, got campaignResult) {
	t.Helper()
	got.wantReason(t, settledFile+"test_red", "always red")
	got.wantReason(t, settledFile+"test_skips", "skips itself")
	got.wantReason(t, settledFile+"test_xfail", "expected failure")
	got.wantReason(t, settledFile+"test_setup", "setup failed", "service is down")
	got.wantReason(t, "plain/tests/test_broken.py::(collection)", "does not collect", "module_that_does_not_exist")
	if x := got.targets["plain/tests/test_broken.py::(collection)"]; strings.Contains(x.Reason, "assure-campaign-") {
		t.Errorf("reason %q names the copy, which is gone when the user reads it", x.Reason)
	}
}

func checkNotReproduced(t *testing.T, got campaignResult) {
	t.Helper()
	for _, name := range []string{"test_unsaved", "test_abort", "test_exit", "test_interrupt", "test_flaky"} {
		c := got.crashers[crashingFile+name]
		if c.Reproduced || c.Note == "" || (c.File != "") != (name == "test_flaky") {
			t.Errorf("%s: %+v; it does not fail again, and the note says why", name, c)
		}
	}
	if c := got.crashers[crashingFile+"test_abort"]; !strings.Contains(c.Counterexample, "Fatal Python error: Aborted") {
		t.Errorf("test_abort: counterexample %q does not say how the interpreter ended", c.Counterexample)
	}
	if c := got.crashers[crashingFile+"test_exit"]; !strings.Contains(c.Counterexample, "exited 3") || !strings.Contains(c.Reproduce, "test_exit[b]") {
		t.Errorf("test_exit: %+v; it names the exit status and the case that exits", c)
	}
	c := got.crashers[crashingFile+"test_unsaved"]
	if m := drawnValue.FindStringSubmatch(c.Counterexample); m == nil || !isRare(t, m[1]) {
		t.Errorf("test_unsaved: counterexample %q", c.Counterexample)
	}
}

func checkReproduced(t *testing.T, f campaignFixture, crashers string, c adapterproto.Crasher) {
	t.Helper()
	if !c.Reproduced || c.Note != "" {
		t.Errorf("%+v; it fails on every replay of its input", c)
	}
	if strings.Contains(c.Counterexample, "assure-campaign-") {
		t.Errorf("counterexample %q names the copy, which is gone when the user reads it", c.Counterexample)
	}
	if saved, err := savedExamples(filepath.Join(crashers, filepath.FromSlash(c.File))); err != nil || c.File == "" || len(saved) == 0 {
		t.Errorf("%q holds no example (%v)", c.File, err)
	}
	// The 100 examples a plain run draws nearly always miss a rare value, so the command has to use
	// the saved one. The machine's smallest failing input is 1000.
	wantReproduces(t, f, c, func(n string) bool { return isRare(t, n) || c.Target == "TestMachine::runTest" && n == "1000" })
}

var drawnValue = regexp.MustCompile(`\bn=(\d+)`)

func isRare(t *testing.T, s string) bool {
	t.Helper()
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return (n*2654435761+1<<31)%(1<<32) < 1<<20
}

// wantReproduces runs a crasher's command as a user would, from the manifest root, and wants it to
// fail on the reported input.
func wantReproduces(t *testing.T, f campaignFixture, c adapterproto.Crasher, fails func(n string) bool) {
	t.Helper()
	values := drawnValue.FindAllStringSubmatch(c.Counterexample, -1)
	if len(values) == 0 || !fails(values[len(values)-1][1]) {
		t.Fatalf("counterexample %q holds no value that fails", c.Counterexample)
	}
	rec := t.TempDir()
	// Properties that fail only after discovery must fail here.
	writeTree(t, rec, map[string]string{"machine.processes": "x\n"})
	cmd := exec.CommandContext(t.Context(), "sh", "-c", c.Reproduce)
	cmd.Dir = f.root
	// The virtualenv is shared, and other tests check that nothing writes to it.
	cmd.Env = append(cleanEnv(), "RECORD="+rec, "TMPDIR="+t.TempDir(), "PYTHONDONTWRITEBYTECODE=1", "CI=true")
	out, err := cmd.CombinedOutput()
	if ee, ok := errors.AsType[*exec.ExitError](err); !ok || ee.ExitCode() != 1 {
		t.Fatalf("%s\n%v; pytest exits 1 when a test fails\n%s", c.Reproduce, err, out)
	}
	if value := values[len(values)-1][0]; !strings.Contains(string(out), value) {
		t.Errorf("%s\ndid not fail on %s:\n%s", c.Reproduce, value, out)
	}
}

// Every property records its inputs, and fails from process FAIL_FROM on, so that a campaign ends
// after two complete rounds.
const seededPy = pyImports + `def seeded(name, n):
    rare(n)
    draw(name, n)
    assert process(name) < int(os.environ["FAIL_FROM"])


@given(numbers)
def test_function(n):
    seeded("function", n)


class TestClass:
    @given(numbers)
    def test_method(self, n):
        seeded("method", n)


class Machine(RuleBasedStateMachine):
    @rule(n=numbers)
    def step(self, n):
        seeded("machine", n)


TestMachine = Machine.TestCase
TestMachine.settings = settings(stateful_step_count=3)


def logged(f):
    @functools.wraps(f)
    def wrapper(*args, **kwargs):
        return f(*args, **kwargs)

    return wrapper


@logged
@given(numbers)
def test_wrapped(n):
    seeded("wrapped", n)


@given(numbers)
def test_red(n):
    process("red")
    rare(n)
    assert n < 0
`

const seededFile = "tests/test_seeded.py::"

var seededTargets = map[string]string{
	"function": seededFile + "test_function", "method": seededFile + "TestClass::test_method",
	"machine": seededFile + "TestMachine::runTest", "wrapped": seededFile + "test_wrapped",
}

type seededCampaign struct {
	campaignResult
	record string
}

func (s seededCampaign) ranRed(t *testing.T) bool {
	t.Helper()
	_, err := os.Stat(filepath.Join(s.record, "red.processes"))
	return err == nil
}

// Two campaigns with one seed draw the same inputs, a third with another seed draws others.
// Discovery draws the same ones on every run, and does not run when its coverage is cached.
func TestCampaignSeedsAndCache(t *testing.T) {
	t.Parallel()
	f := newCampaignFixture(t, []string{""}, "", pyUnit("", map[string]string{"tests/test_seeded.py": seededPy}))
	cache, crashers := filepath.Join(t.TempDir(), "coverage"), t.TempDir()
	campaign := func(t *testing.T, seed uint64, cache string, failFrom int) seededCampaign {
		s := seededCampaign{record: t.TempDir()}
		s.campaignResult = campaignCall{campaignFixture: f, scope: scopedRare, record: s.record, crashers: crashers, cache: cache, budget: time.Minute, seed: seed,
			env: []string{"FAIL_FROM=" + strconv.Itoa(failFrom), "CI=true"}}.run(t)
		want := map[string]string{seededFile + "test_red": "failing"}
		for _, name := range seededTargets {
			want[name] = "ran"
		}
		s.wantTargets(t, want)
		return s
	}
	first := campaign(t, 1, cache, 4)
	if !first.ranRed(t) {
		t.Fatal("test_red did not record its process, so its absence later would show nothing")
	}
	saved := savedFiles(t, crashers)
	t.Run("later campaigns", func(t *testing.T) {
		t.Run("same seed", func(t *testing.T) {
			t.Parallel()
			checkSameSeed(t, first, campaign(t, 1, cache, 3))
		})
		t.Run("another seed", func(t *testing.T) {
			t.Parallel()
			checkAnotherSeed(t, first, campaign(t, 2, "", 3))
		})
	})
	now := savedFiles(t, crashers)
	for file, data := range saved {
		if now[file] != data {
			t.Errorf("a later campaign changed or deleted the saved %s", file)
		}
	}
}

func savedFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err == nil && e.Type().IsRegular() {
			out[p] = readFile(t, p)
		}
		return err
	})
	if err != nil || len(out) == 0 {
		t.Fatalf("%s holds %d saved files (%v)", dir, len(out), err)
	}
	return out
}

// checkSameSeed takes the first campaign, which ran discovery and three rounds, and one that ran
// three rounds with cached coverage.
func checkSameSeed(t *testing.T, first, again seededCampaign) {
	t.Helper()
	if again.ranRed(t) {
		t.Error("test_red ran again; a campaign with cached coverage gathers none")
	}
	for name, target := range seededTargets {
		a, b := drawn(t, first.record, name), drawn(t, again.record, name)
		if len(a) < 4 || len(b) < 3 {
			t.Fatalf("%s: recorded %d and %d processes, want discovery with 3 rounds, and 3 rounds", name, len(a), len(b))
		}
		a = a[1:]
		if !slices.Equal(a[0], b[0]) {
			t.Errorf("%s: with one campaign seed, the first round drew\n%v\nand\n%v", name, a[0], b[0])
		}
		// Later rounds are sized by the time the one before took, and Hypothesis generates the first tenth
		// of a round's examples, up to 50, in another way. Rounds of two sizes agree only within the smaller tenth.
		if n := min(len(a[1]), len(b[1]), 500) / 10; n < 10 || !slices.Equal(a[1][:n], b[1][:n]) {
			t.Errorf("%s: with one campaign seed, the second rounds differ in their first %d inputs", name, n)
		}
		if samePrefix(a[0], a[1]) {
			t.Errorf("%s: both rounds drew %v; each has its own seed", name, a[0])
		}
		if x, y := first.crashers[target], again.crashers[target]; x.File == "" || x.File != y.File {
			t.Errorf("%s: one failure saved in %q and %q", name, x.File, y.File)
		}
	}
}

func checkAnotherSeed(t *testing.T, first, other seededCampaign) {
	t.Helper()
	for name := range seededTargets {
		a, b := drawn(t, first.record, name), drawn(t, other.record, name)
		if len(b) < 2 || !slices.Equal(a[0], b[0]) {
			t.Errorf("%s: on one commit, discovery drew\n%v\nand\n%v", name, a[0], b)
		} else if samePrefix(a[1], b[1]) {
			t.Errorf("%s: campaigns with seeds 1 and 2 drew the same inputs %v", name, a[1])
		}
	}
}

func samePrefix(a, b []string) bool {
	n := min(len(a), len(b))
	return slices.Equal(a[:n], b[:n])
}

const optionsPy = pyImports + `@given(numbers)
def test_red_1(n):
    assert rare(n) and False


@given(numbers)
def test_red_2(n):
    assert rare(n) and False


@given(numbers)
def test_red_3(n):
    assert rare(n) and False


@pytest.mark.slow
@given(numbers)
def test_excluded(n):
    rare(n)


slept = []


@pytest.mark.timeout(1)
@given(numbers)
def test_draws(n):
    rare(n)
    draw("draws", n)
    if process("draws") == 2 and not slept:
        slept.append(True)
        time.sleep(0.3)  # Hypothesis's default deadline is 200 ms.
    assert process("draws") == 1 or sys.gettrace() is None, "a round measures coverage, which slows it"
    assert process("draws") < 4
`

// timeoutPy stands in for pytest-timeout, which the synced project lacks: a limit of 0 turns it off,
// and any other stops the test.
const timeoutPy = `import pytest


class Timeout:
    @pytest.hookimpl(tryfirst=True)
    def pytest_runtest_call(self, item):
        marker = item.get_closest_marker("timeout")
        if marker is None or marker.args[0] != 0:
            pytest.fail("Timeout")


def pytest_configure(config):
    config.pluginmanager.register(Timeout(), "timeout")
`

// Options that stop at the first failure, leave tests out, demand coverage, or fix the seed are
// common in a project's addopts, as are limits on a test's time.
func TestCampaignWithProjectOptions(t *testing.T) {
	t.Parallel()
	f := newCampaignFixture(t, []string{""}, "-x -m 'not slow' --cov=src --cov-fail-under=100 --hypothesis-seed=11",
		pyUnit("", map[string]string{"tests/test_options.py": optionsPy, "tests/conftest.py": timeoutPy, "tests/test_broken.py": "import hypothesis, absent_module\n"}))
	rec := t.TempDir()
	got := campaignCall{campaignFixture: f, scope: scopedRare, record: rec, budget: time.Minute, seed: 7}.run(t)
	const file = "tests/test_options.py::"
	got.wantTargets(t, map[string]string{
		file + "test_red_1": "failing", file + "test_red_2": "failing", file + "test_red_3": "failing", file + "test_draws": "ran",
		"tests/test_broken.py::(collection)": "not-run",
	})
	rounds := drawn(t, rec, "draws")
	if x := got.targets[file+"test_draws"]; x.Runs != 3 || len(rounds) < 4 {
		t.Fatalf("%+v ran in %d processes; it fails in its third round, and no option may end it sooner", x, len(rounds))
	}
	if slices.Equal(rounds[1][:100], rounds[2][:100]) {
		t.Errorf("--hypothesis-seed made two rounds draw the same inputs: %v", rounds[1])
	}
	// The replay and the command run with the project's seed, which turns the example database off.
	if c := got.crashers[file+"test_draws"]; c.File == "" || !c.Reproduced && c.Note == "" {
		t.Errorf("%+v; the failing input is saved, and a failure that did not recur says why", c)
	}
}

func TestCampaignWithoutCoverageTools(t *testing.T) {
	t.Parallel()
	property := pyImports + "@given(numbers)\ndef test_codec(n):\n    assert not rare(n)\n\n\ndef test_example():\n    assert not rare(1)\n"
	f := newCampaignFixture(t, []string{""}, "", pyUnit("", map[string]string{
		"src/codec.py":              "from src.stages.rounding import rare\n",
		"tests/test_codec_fuzz.py":  property,
		"tests/test_pipeline.py":    property,
		"tests/test_absent_fuzz.py": property,
	})).altered(t, func(src, _ string) bool {
		name := filepath.Base(src)
		return strings.Contains(name, "coverage") || strings.HasPrefix(name, "pytest_cov")
	})
	got := campaignCall{campaignFixture: f, scope: adapterkit.Scope{{Path: "src/codec.py"}, {Path: "src/pipeline.py"}}, budget: time.Minute, seed: 7}.run(t)
	const target = "tests/test_codec_fuzz.py::test_codec"
	got.wantTargets(t, map[string]string{target: "ran"})
	if x := got.targets[target]; x.FoundBy != "name" {
		t.Errorf("found by %q, want name", x.FoundBy)
	}
	if c := got.crashers[target]; !c.Reproduced {
		t.Errorf("crasher %+v", c)
	}
	if v, ok := got.ToolVersions["coverage"]; ok {
		t.Errorf("reports coverage %s, which is not installed", v)
	}
}

// A renamed attribute must not leave rounds unseeded without a word.
func TestCampaignWithoutTheSeedAttribute(t *testing.T) {
	t.Parallel()
	f := newCampaignFixture(t, []string{""}, "", pyUnit("", map[string]string{
		"tests/test_a.py": pyImports + "@given(numbers)\ndef test_a(n):\n    rare(n)\n",
	})).altered(t, func(src, dst string) bool {
		if filepath.Base(src) != "hypothesis" {
			return false
		}
		if err := os.CopyFS(dst, os.DirFS(src)); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"core.py", "stateful.py"} {
			p := filepath.Join(dst, name)
			old := readFile(t, p)
			renamed := strings.ReplaceAll(old, "_hypothesis_internal_use_seed", "_hypothesis_internal_seed")
			if renamed == old {
				t.Fatalf("%s does not mention the attribute", p)
			}
			if err := os.WriteFile(p, []byte(renamed), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return true
	})
	got := campaignCall{campaignFixture: f, scope: scopedRare, budget: 30 * time.Second, seed: 7}.run(t)
	got.wantTargets(t, map[string]string{"tests/test_a.py::test_a": "not-run"})
	got.wantReason(t, "tests/test_a.py::test_a", "Hypothesis "+got.ToolVersions["hypothesis"])
}

// Discovery that ends early leaves nothing measured: every target is not run, and nothing is cached.
func TestCampaignDiscoveryCutShort(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		budget       time.Duration
		body, reason string
	}{
		"budget spent":           {4 * time.Second, "time.sleep(3600)", "budget"},
		"interpreter aborts":     {time.Minute, "os.abort()", "Fatal Python error"},
		"interpreter exits":      {time.Minute, "os._exit(3)", "exited 3"},
		"interpreter exits as 0": {time.Minute, "os._exit(0)", "stopped"},
	} {
		t.Run(name, func(t *testing.T) {
			if name == "budget spent" && os.Getenv("ASSURE_SKIP_TIMED") != "" {
				t.Skip("ASSURE_SKIP_TIMED is set: a slow machine spends the budget before pytest lists the tests")
			}
			t.Parallel()
			f := newCampaignFixture(t, []string{""}, "", pyUnit("", map[string]string{
				"tests/test_a.py": pyImports + "@given(numbers)\ndef test_a(n):\n    rare(n)\n\n\n@given(numbers)\ndef test_ends(n):\n    rare(n)\n    " + c.body + "\n",
			}))
			cache := filepath.Join(t.TempDir(), "coverage")
			got := campaignCall{campaignFixture: f, scope: scopedRare, cache: cache, budget: c.budget, seed: 7}.run(t)
			x := got.targets["tests/test_a.py::test_ends"]
			if len(got.targets) == 0 || x.Status != "not-run" || !strings.Contains(x.Reason, c.reason) {
				t.Errorf("targets %v; test_ends is not run, for a reason that mentions %q", got.targets, c.reason)
			}
			for k, x := range got.targets {
				if x.Status != "not-run" {
					t.Errorf("%s: %s", k, x.Status)
				}
			}
			wantNoFiles(t, cache, "the lines test_ends runs are unknown")
		})
	}
}

// The budget can end before pytest has listed any test. The next campaign on the commit must not take
// that for a unit without properties.
func TestCampaignWithNoTimeForDiscovery(t *testing.T) {
	t.Parallel()
	f := newCampaignFixture(t, []string{""}, "", pyUnit("", map[string]string{
		"tests/test_a.py": pyImports + "@given(numbers)\ndef test_a(n):\n    rare(n)\n    assert n < 0\n",
	}))
	cache := filepath.Join(t.TempDir(), "coverage")
	call := campaignCall{campaignFixture: f, scope: scopedRare, cache: cache, budget: time.Millisecond, seed: 7}
	first := call.run(t)
	first.wantTargets(t, map[string]string{"pyproject.toml::(collection)": "not-run"})
	first.wantReason(t, "pyproject.toml::(collection)", "the budget ended")
	wantNoFiles(t, cache, "discovery did not finish")
	call.budget = 30 * time.Second
	call.run(t).wantTargets(t, map[string]string{"tests/test_a.py::test_a": "failing"})
}

func TestCampaignWithoutAVirtualenvIsEnvironment(t *testing.T) {
	t.Parallel()
	f := newCampaignFixture(t, []string{""}, "", pyUnit("", nil))
	c := campaignCall{campaignFixture: f, scope: scopedRare, budget: time.Minute}
	c.env = []string{"UV_PROJECT_ENVIRONMENT=" + filepath.Join(t.TempDir(), "absent")}
	if got := c.run(t); got.Environment == nil || !strings.Contains(got.Environment.Message, "uv sync --locked") || len(got.targets) > 0 {
		t.Fatalf("environment %+v, targets %v; the message says how to install the tools", got.Environment, got.targets)
	}
}

func TestCampaignUsageErrorsRunNoTool(t *testing.T) {
	bin, dir := t.TempDir(), t.TempDir()
	marker := filepath.Join(bin, "marker")
	for _, tool := range []string{"git", "uv", "python", "python3"} {
		exe(t, filepath.Join(bin, tool), "#!/bin/sh\necho \"$0 $*\" >>'"+marker+"'\nexit 1\n")
	}
	t.Setenv("PATH", bin)
	scope := filepath.Join(bin, "scope.json")
	if err := os.WriteFile(scope, []byte(`[{"path":"a.py"}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	valid := map[string]string{"scope": scope, "budget": "10s", "seed": "1", "out": filepath.Join(dir, "out"), "crashers": filepath.Join(dir, "crashers")}
	campaign := func(flags map[string]string, extra ...string) (code int, stdout, stderr string) {
		args := []string{"campaign"}
		for _, k := range slices.Sorted(maps.Keys(flags)) {
			args = append(args, "--"+k, flags[k])
		}
		var o, e bytes.Buffer
		code = run(append(args, extra...), &o, &e)
		return code, o.String(), e.String()
	}
	check := func(what string, flags map[string]string, extra ...string) {
		if code, stdout, stderr := campaign(flags, extra...); code != 2 || stdout != "" || stderr == "" {
			t.Errorf("%s: exit %d, stdout %q, stderr %q; a usage error exits 2 and says why", what, code, stdout, stderr)
		}
	}
	for name := range valid {
		without := maps.Clone(valid)
		delete(without, name)
		check("without --"+name, without)
	}
	for _, bad := range [][2]string{{"budget", "0s"}, {"budget", "-1s"}, {"budget", "soon"}, {"seed", "-1"}, {"scope", filepath.Join(dir, "absent")}} {
		flags := maps.Clone(valid)
		flags[bad[0]] = bad[1]
		check("--"+bad[0]+" "+bad[1], flags)
	}
	check("extra argument", valid, "a.py")
	check("unknown flag", valid, "--changed-from=HEAD")
	wantNoFiles(t, dir, "every campaign was rejected")
	if ran, err := os.ReadFile(marker); err == nil {
		t.Errorf("a rejected campaign ran tools:\n%s", ran)
	}
	if code, _, _ := campaign(valid); code == 2 {
		t.Error("valid arguments are a usage error too, so the checks above show nothing")
	}
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("a valid campaign ran none of the marked tools (%v), so the marker shows nothing", err)
	}
}

func TestDescribeAdvertisesCampaign(t *testing.T) {
	if v, _ := invoke(t, "describe"); v["campaign"] != true {
		t.Fatalf("campaign = %v; without it, assure fuzz reports that this adapter does not support campaigns", v["campaign"])
	}
}
