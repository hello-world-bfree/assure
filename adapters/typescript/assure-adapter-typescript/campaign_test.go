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

// These make TestMain run this binary as the adapter, as vitest, or as a vitest worker. A campaign
// needs its own process, because several run at once, each with its own directory and environment.
const (
	asAdapter = "ASSURE_TEST_AS_ADAPTER"
	asVitest  = "ASSURE_TEST_AS_VITEST"
	asWorker  = "ASSURE_TEST_AS_WORKER"
)

func TestMain(m *testing.M) {
	switch {
	case os.Getenv(asWorker) != "":
		fakeWorker()
	case os.Getenv(asVitest) != "":
		os.Exit(fakeVitest(os.Args[1:]))
	case os.Getenv(asAdapter) != "":
		main()
	}
	os.Exit(m.Run())
}

type campaignFixture struct {
	root string
	bin  string // goes first on PATH
}

func commitTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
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
}

func cleanEnv() []string {
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		return strings.HasPrefix(kv, "ASSURE_") || strings.HasPrefix(kv, "VITEST") || strings.HasPrefix(kv, "NODE_") || strings.HasPrefix(kv, "CI=")
	})
	// Built with -race, this binary sleeps for a second when it exits, and a campaign starts it many times.
	return append(env, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GORACE=atexit_sleep_ms=0")
}

// fakeUnits commits units that use the fake vitest. tools are those installed at the top.
func fakeUnits(t *testing.T, units []string, tools []string, files map[string]string) campaignFixture {
	t.Helper()
	files = maps.Clone(files)
	files[".gitignore"], files["package-lock.json"] = "node_modules/\n", "{}"
	for _, unit := range units {
		files[unit+"package.json"] = "{}"
		files[unit+"src/a.ts"] = "export function a() {\n  return 1;\n}\n"
	}
	root, bin := realTempDir(t), t.TempDir()
	commitTree(t, root, files)
	for _, name := range tools {
		installTool(t, root, name, toolNamed(t, name).lo)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	exe(t, filepath.Join(root, "node_modules", ".bin", "vitest"), "#!/bin/sh\n"+asVitest+"=1 exec '"+self+"' \"$@\"\n")
	exe(t, filepath.Join(bin, "node"), "#!/bin/sh\necho "+fakeNodeVersion+"\n")
	return campaignFixture{root: root, bin: bin}
}

var withCoverage = []string{"@vitest/coverage-v8", "fast-check", "vitest"}

type campaignCall struct {
	campaignFixture
	dir             string // the manifest root, below the fixture's
	scope           adapterkit.Scope
	crashers, cache string
	record          string
	budget          time.Duration
	seed            uint64
}

// command prepares the adapter process. tmp is its private temporary directory.
func (c campaignCall) command(t *testing.T) (cmd *exec.Cmd, tmp string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	scope := filepath.Join(t.TempDir(), "scope.json")
	if err := writeJSON(scope, c.scope); err != nil {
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
	cmd = exec.CommandContext(t.Context(), self, args...)
	cmd.Dir = filepath.Join(c.root, c.dir)
	cmd.Env = append(cleanEnv(), asAdapter+"=1", "TMPDIR="+tmp, "RECORD="+c.record)
	if c.bin != "" {
		cmd.Env = append(cmd.Env, "PATH="+c.bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	return cmd, tmp
}

// campaignSlots bounds the campaigns that run at once. More would compete for processors, and a
// starved round completes fewer runs than its share allows.
var campaignSlots = make(chan struct{}, 6)

func holdCampaignSlot() (release func()) {
	campaignSlots <- struct{}{}
	return func() { <-campaignSlots }
}

// output runs the campaign and checks that it stays in its budget and leaves the work tree, the
// installed packages and the temporary directory as they were.
func (c campaignCall) output(t *testing.T) []byte {
	t.Helper()
	defer holdCampaignSlot()()
	cmd, tmp := c.command(t)
	tree := treeState(t, c.root)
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
	// The copy is gone when a reader sees the response.
	if bytes.Contains(stdout.Bytes(), []byte(tmp)) {
		t.Errorf("the response names a place in the copy, which is under %s", tmp)
	}
	return stdout.Bytes()
}

func (c campaignCall) run(t *testing.T) campaignResult {
	t.Helper()
	return decodeCampaign(t, c.output(t))
}

// treeState is git's view of the repository, and every file outside .git with its mode and content,
// node_modules included.
func treeState(t *testing.T, dir string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", "status", "--porcelain", "--ignored", "-uall")
	cmd.Dir, cmd.Env = dir, cleanEnv()
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(out) + treeFiles(t, dir)
}

type campaignResult struct {
	adapterproto.Campaign
	targets  map[string]adapterproto.CampaignTarget
	crashers map[string]adapterproto.Crasher
}

// decodeCampaign applies the checks assure itself makes of a response, and keys its entries by path.
func decodeCampaign(t *testing.T, raw []byte) campaignResult {
	t.Helper()
	if vs, err := schemas.Validate(schemas.AdapterCampaign, raw); err != nil || len(vs) > 0 {
		t.Fatalf("campaign response invalid: %v %v\n%s", err, vs, raw)
	}
	if bytes.Contains(raw, []byte(`"inputs"`)) {
		t.Errorf("the response counts inputs, which fast-check does not report: %s", raw)
	}
	res := campaignResult{targets: map[string]adapterproto.CampaignTarget{}, crashers: map[string]adapterproto.Crasher{}}
	if err := json.Unmarshal(raw, &res.Campaign); err != nil {
		t.Fatal(err)
	}
	for _, x := range res.Targets {
		if x.Name != filepath.Base(x.Path) && x.Name != "(test files)" {
			t.Errorf("target %q of %s; a target is a test file", x.Name, x.Path)
		}
		if _, dup := res.targets[x.Path]; dup {
			t.Fatalf("target %s is listed twice; assure rejects such a response", x.Path)
		}
		res.targets[x.Path] = x
	}
	for _, x := range res.Crashers {
		if _, dup := res.crashers[x.Path]; dup {
			t.Fatalf("%s has two crashers; a target stops at its first failure", x.Path)
		}
		if res.targets[x.Path].Status != "ran" {
			t.Fatalf("crasher for %s, whose target entry is %+v; assure rejects a crasher whose target did not run", x.Path, res.targets[x.Path])
		}
		res.crashers[x.Path] = x
	}
	wantMeasurementsOfTargets(t, res)
	return res
}

// wantMeasurementsOfTargets applies the checks assure makes of the measurements in a response.
func wantMeasurementsOfTargets(t *testing.T, res campaignResult) {
	t.Helper()
	steps := map[string]int{}
	for _, m := range res.Measurements {
		if m.Target != filepath.Base(m.Path) {
			t.Errorf("measurement %+v; a target is named after its file", m)
		}
		steps[m.Path]++
	}
	for path, x := range res.targets {
		scan := strings.Contains(x.Name, ".sensitivity.")
		if kind := x.Kind == adapterproto.SensitivityTarget; kind != scan {
			t.Errorf("%s has kind %q", path, x.Kind)
		}
		if x.StepsRun != steps[path] || scan && (x.Status == "ran") != (x.StepsRun > 0) {
			t.Errorf("%+v has %d measurements; assure rejects a response where the counts differ", x, steps[path])
		}
		delete(steps, path)
	}
	if len(steps) > 0 {
		t.Errorf("measurements of %v, which are no targets", steps)
	}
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

// numbered returns the content of name.1, name.2 and so on, one for each process.
func numbered(t *testing.T, dir, name string) []string {
	t.Helper()
	var out []string
	for i := 1; ; i++ {
		file := filepath.Join(dir, fmt.Sprintf("%s.%d", name, i))
		if _, err := os.Stat(file); errors.Is(err, fs.ErrNotExist) {
			return out
		}
		out = append(out, strings.TrimSpace(readFile(t, file)))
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
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func wantSaved(t *testing.T, crashers string, c adapterproto.Crasher) {
	t.Helper()
	if c.File == "" {
		t.Errorf("%+v is not saved", c)
		return
	}
	text := readFile(t, filepath.Join(crashers, filepath.FromSlash(c.File)))
	if !strings.Contains(text, c.Reproduce) || !strings.Contains(text, c.Counterexample) || !strings.Contains(c.Reproduce, "ASSURE_SEED="+c.Seed+" ") {
		t.Errorf("saved %q for %+v; it holds the command, with its seed, and the counterexample", text, c)
	}
}

func fixedSeed(t *testing.T, root string) string {
	t.Helper()
	seed, err := assureSeed(root)
	if err != nil {
		t.Fatal(err)
	}
	return seed
}

func wantFreshSeeds(t *testing.T, seeds []string, fixed string) {
	t.Helper()
	seen := map[string]bool{fixed: true}
	for _, s := range seeds {
		if n, err := strconv.ParseInt(s, 10, 32); err != nil || n < 0 || seen[s] {
			t.Errorf("seeds %v beside the fixed %s; each round has a new one, from 0 to 2^31-1", seeds, fixed)
			return
		}
		seen[s] = true
	}
}

var scopedA = adapterkit.Scope{{Path: "src/a.ts", Ranges: [][2]int{{2, 2}}}}

func TestCampaignSeedsAndCache(t *testing.T) {
	t.Parallel()
	f := fakeUnits(t, []string{""}, withCoverage, map[string]string{
		"tests/fails.test.ts":  fakeFile(t, fakeTest{Lines: []int{2}, FailFrom: 4}),
		"tests/flaky.test.ts":  fakeFile(t, fakeTest{Lines: []int{1, 2}, FailIn: []int{3}}),
		"tests/red.test.ts":    fakeFile(t, fakeTest{Lines: []int{2}, FailFrom: 1}),
		"tests/beside.test.ts": fakeFile(t, fakeTest{Lines: []int{1, 3}}),
		"tests/plain.test.ts":  strings.ReplaceAll(fakeFile(t, fakeTest{Lines: []int{2}}), "fast-check", "vitest"),
	})
	crashers, cache := t.TempDir(), filepath.Join(t.TempDir(), "coverage")
	writeTree(t, crashers, map[string]string{"earlier/crasher.txt": "kept"})
	campaign := func(seed uint64, cache string) (campaignResult, map[string][]string) {
		rec := t.TempDir()
		got := campaignCall{campaignFixture: f, scope: scopedA, crashers: crashers, cache: cache, record: rec, budget: time.Minute, seed: seed}.run(t)
		got.wantTargets(t, map[string]string{"tests/fails.test.ts": "ran", "tests/flaky.test.ts": "ran", "tests/red.test.ts": "failing"})
		got.wantReason(t, "tests/red.test.ts", "Counterexample: [0]")
		seeds := map[string][]string{}
		for _, name := range []string{"fails", "flaky", "red", "beside", "plain"} {
			seeds[name] = numbered(t, rec, name+".test.ts")
		}
		return got, seeds
	}
	first, one := campaign(1, cache)
	saved := savedFiles(t, crashers)
	fixed := fixedSeed(t, f.root)
	// Discovery, three rounds of which the last fails, and its replay.
	if s := one["fails"]; len(s) != 5 || s[0] != fixed || s[4] != s[3] || first.targets["tests/fails.test.ts"].Runs != 3 {
		t.Fatalf("fails.test.ts ran with seeds %v and reported %+v", s, first.targets["tests/fails.test.ts"])
	}
	wantFreshSeeds(t, one["fails"][1:4], fixed)
	checkFakeCrashers(t, crashers, first, one)

	again, two := campaign(1, cache)
	if len(two["red"])+len(two["beside"]) > 0 {
		t.Errorf("processes %v; a campaign with cached coverage gathers none", two)
	}
	// Without discovery, process 4 is round 4.
	if s := two["fails"]; len(s) != 5 || !slices.Equal(s[:3], one["fails"][1:4]) {
		t.Errorf("with one campaign seed, rounds had seeds %v and %v", one["fails"], s)
	}
	if again.targets["tests/red.test.ts"] != first.targets["tests/red.test.ts"] {
		t.Errorf("the cache changed %+v into %+v", first.targets["tests/red.test.ts"], again.targets["tests/red.test.ts"])
	}
	_, other := campaign(2, "")
	if s := other["fails"]; s[0] != fixed || slices.ContainsFunc(s[1:], func(x string) bool { return slices.Contains(one["fails"], x) }) {
		t.Errorf("campaigns with seeds 1 and 2 had rounds with seeds %v and %v", one["fails"], s)
	}
	wantKept(t, saved, savedFiles(t, crashers))
}

func wantKept(t *testing.T, saved, now map[string]string) {
	t.Helper()
	for file, data := range saved {
		if now[file] != data {
			t.Errorf("a later campaign changed or deleted the saved %s", file)
		}
	}
}

func checkFakeCrashers(t *testing.T, crashers string, got campaignResult, seeds map[string][]string) {
	t.Helper()
	if len(seeds["red"]) != 1 || len(seeds["beside"]) != 1 || len(seeds["plain"]) != 0 {
		t.Errorf("processes %v; red and beside run in discovery only, and plain, which does not import fast-check, never", seeds)
	}
	if len(got.crashers) != 2 {
		t.Fatalf("crashers %+v", got.crashers)
	}
	fails, flaky := got.crashers["tests/fails.test.ts"], got.crashers["tests/flaky.test.ts"]
	wantSaved(t, crashers, fails)
	wantSaved(t, crashers, flaky)
	if !fails.Reproduced || fails.Note != "" || fails.Seed != seeds["fails"][3] || fails.Counterexample != "holds\nCounterexample: [0]" || got.targets[fails.Path].Seconds <= 0 {
		t.Errorf("%+v; it fails again with the seed of its round", fails)
	}
	if flaky.Reproduced || !strings.Contains(flaky.Note, "passed when it was replayed") {
		t.Errorf("%+v; it passed when it was replayed", flaky)
	}
	checkTools(t, got)
}

func checkTools(t *testing.T, got campaignResult) {
	t.Helper()
	for _, tool := range []string{"node", "vitest", "fast-check", "@vitest/coverage-v8"} {
		if got.ToolVersions[tool] == "" || tool != "node" && got.PinnedBy[tool] != "package-lock.json" {
			t.Errorf("%s: version %q pinned by %q", tool, got.ToolVersions[tool], got.PinnedBy[tool])
		}
	}
}

func TestCampaignWithoutCoverageToolPairsByName(t *testing.T) {
	t.Parallel()
	fails := fakeFile(t, fakeTest{FailFrom: 2})
	f := fakeUnits(t, []string{""}, []string{"fast-check", "vitest"}, map[string]string{
		"src/a.fuzz.test.ts": fails, "src/a.test.ts": fails, "tests/a.fuzz.test.ts": fails, "src/b.fuzz.test.ts": fails, "src/c.ts": "export {};\n", "src/d.ts": "export {};\n",
	})
	// An ignored file is not in the copy.
	writeTree(t, f.root, map[string]string{"src/d.fuzz.test.ts": fails, ".git/info/exclude": "src/d.fuzz.test.ts\n"})
	cache := filepath.Join(t.TempDir(), "coverage")
	got := campaignCall{campaignFixture: f, scope: adapterkit.Scope{{Path: "src/a.ts"}, {Path: "src/c.ts"}, {Path: "src/d.ts"}}, cache: cache, budget: time.Minute}.run(t)
	got.wantTargets(t, map[string]string{"src/a.fuzz.test.ts": "ran"})
	if x := got.targets["src/a.fuzz.test.ts"]; x.FoundBy != "name" {
		t.Errorf("found by %q, want name", x.FoundBy)
	}
	if v, ok := got.ToolVersions["@vitest/coverage-v8"]; ok {
		t.Errorf("reports coverage %s, which is not installed", v)
	}
	wantNoFiles(t, cache, "no coverage was gathered")
}

func TestCampaignWithNoTarget(t *testing.T) {
	t.Parallel()
	for name, files := range map[string]map[string]string{
		"no test file":         {},
		"none reaches a scope": {"tests/beside.test.ts": fakeFile(t, fakeTest{Lines: []int{1}})},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := fakeUnits(t, []string{""}, withCoverage, files)
			got := campaignCall{campaignFixture: f, scope: scopedA, budget: time.Minute}.run(t)
			if len(got.targets) > 0 || got.Environment != nil {
				t.Errorf("targets %v, environment %v; no target covers the scope", got.targets, got.Environment)
			}
		})
	}
}

// A unit's vitest also finds the tests of a package nested in it, and both units hold scoped files.
func TestCampaignListsANestedUnitsTestOnce(t *testing.T) {
	t.Parallel()
	f := fakeUnits(t, []string{"", "packages/p/"}, withCoverage, map[string]string{
		"packages/p/tests/p.test.ts": fakeFile(t, fakeTest{Lines: []int{2}, FailFrom: 3}),
	})
	scope := adapterkit.Scope{{Path: "src/a.ts"}, {Path: "packages/p/src/a.ts"}}
	raw := campaignCall{campaignFixture: f, scope: scope, budget: time.Minute}.output(t)
	decodeCampaign(t, raw).wantTargets(t, map[string]string{"packages/p/tests/p.test.ts": "ran"})
}

// Without the lines of a test that ended vitest, whether it reaches the scope is unknown.
func TestCampaignReportsATestThatEndsVitest(t *testing.T) {
	t.Parallel()
	f := fakeUnits(t, []string{""}, withCoverage, map[string]string{
		"tests/a.test.ts": fakeFile(t, fakeTest{Lines: []int{1}}), "tests/b.test.ts": fakeFile(t, fakeTest{Dies: true}),
	})
	got := campaignCall{campaignFixture: f, scope: scopedA, budget: time.Minute}.run(t)
	got.wantTargets(t, map[string]string{"tests/b.test.ts": "failing"})
	got.wantReason(t, "tests/b.test.ts", "signal")
}

func TestCampaignWithNoSourceInScope(t *testing.T) {
	t.Parallel()
	f := fakeUnits(t, []string{""}, withCoverage, map[string]string{"tests/a.test.ts": fakeFile(t, fakeTest{BrokenIn: []int{1}})})
	rec := t.TempDir()
	got := campaignCall{campaignFixture: f, scope: adapterkit.Scope{{Path: "tests/a.test.ts"}}, record: rec, budget: time.Minute}.run(t)
	got.wantTargets(t, map[string]string{})
	wantNoFiles(t, rec, "the scope holds no source file")
}

func TestCampaignBelowItsUnit(t *testing.T) {
	t.Parallel()
	test := func(line int) string {
		return fakeFile(t, fakeTest{Source: "sub/src/b.ts", Lines: []int{line}, FailFrom: 2})
	}
	f := fakeUnits(t, []string{""}, withCoverage, map[string]string{
		"sub/src/b.ts": "export {};\n", "tests/above.test.ts": test(2), "sub/tests/below.test.ts": test(2), "sub/tests/beside.test.ts": test(1),
	})
	got := campaignCall{campaignFixture: f, dir: "sub", scope: adapterkit.Scope{{Path: "src/b.ts", Ranges: [][2]int{{2, 2}}}}, budget: time.Minute}.run(t)
	// A test above the manifest root has no path to report.
	got.wantTargets(t, map[string]string{"tests/below.test.ts": "ran"})
	if c := got.crashers["tests/below.test.ts"]; !strings.HasPrefix(c.Reproduce, "(cd .. && ") || !strings.Contains(c.Reproduce, " sub/tests/below.test.ts ") {
		t.Errorf("%q does not run in the unit", c.Reproduce)
	}
}

func TestCampaignDropsTargetsThatDoNotFit(t *testing.T) {
	t.Parallel()
	test := fakeFile(t, fakeTest{Lines: []int{2}, FailFrom: 2})
	f := fakeUnits(t, []string{""}, withCoverage, map[string]string{"tests/a.test.ts": test, "tests/b.test.ts": test})
	got := campaignCall{campaignFixture: f, scope: scopedA, budget: 9 * time.Second}.run(t)
	dropped := 0
	for name, x := range got.targets {
		if x.Status == "not-run" {
			dropped++
			got.wantReason(t, name, "less than 5s")
		}
	}
	if len(got.targets) != 2 || dropped != 1 {
		t.Errorf("targets %v; one fits in 9 seconds, and the other is not run", got.targets)
	}
}

// The file passed with its fixed seed, so a hook that fails in a later round fails because of the inputs.
func TestCampaignFailsOutsideTestsInALaterRound(t *testing.T) {
	t.Parallel()
	for name, hook := range map[string]bool{"file": false, "hook": true} {
		for _, again := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, again %v", name, again), func(t *testing.T) {
				t.Parallel()
				test := fakeTest{Lines: []int{2}, BrokenIn: []int{4}, Hook: hook}
				if again {
					test.BrokenIn = []int{4, 5}
				}
				f, crashers := fakeUnits(t, []string{""}, withCoverage, map[string]string{"tests/a.test.ts": fakeFile(t, test)}), t.TempDir()
				got := campaignCall{campaignFixture: f, scope: scopedA, crashers: crashers, budget: time.Minute}.run(t)
				got.wantTargets(t, map[string]string{"tests/a.test.ts": "ran"})
				c := got.crashers["tests/a.test.ts"]
				if x := got.targets["tests/a.test.ts"]; x.Runs != 3 || c.Reproduced != again || (c.Note == "") != again {
					t.Errorf("%+v, crasher %+v; it fails in round 3, and in its replay: %v", x, c, again)
				}
				if want := "Error: cannot find ./nope imported from tests/broken.ts"; c.Counterexample != want {
					t.Errorf("counterexample %q, want %q", c.Counterexample, want)
				}
				if strings.Contains(c.Reproduce, " -t ") {
					t.Errorf("%q names a test, though none failed", c.Reproduce)
				}
				wantSaved(t, crashers, c)
			})
		}
	}
}

func TestCampaignKeepsTheRunsBeforeAnUnreadableRound(t *testing.T) {
	t.Parallel()
	f := fakeUnits(t, []string{""}, withCoverage, map[string]string{
		"tests/later.test.ts": fakeFile(t, fakeTest{Lines: []int{2}, NoReport: []int{4}}), "tests/first.test.ts": fakeFile(t, fakeTest{Lines: []int{2}, NoReport: []int{2}}),
	})
	got := campaignCall{campaignFixture: f, scope: scopedA, budget: time.Minute}.run(t)
	got.wantTargets(t, map[string]string{"tests/later.test.ts": "ran", "tests/first.test.ts": "not-run"})
	got.wantReason(t, "tests/first.test.ts", "exited 3")
	if x := got.targets["tests/later.test.ts"]; x.Runs != 2 || len(got.crashers) > 0 {
		t.Errorf("%+v, crashers %v; two rounds were complete", x, got.crashers)
	}
}

func nestedUnits(t *testing.T, test fakeTest) campaignCall {
	t.Helper()
	f := fakeUnits(t, []string{"", "packages/p/"}, withCoverage, map[string]string{"packages/p/tests/p.test.ts": fakeFile(t, test)})
	return campaignCall{campaignFixture: f, scope: adapterkit.Scope{{Path: "src/a.ts"}, {Path: "packages/p/src/a.ts"}}, budget: time.Minute}
}

const nestedTest = "packages/p/tests/p.test.ts"

// Processes 1 and 2 are the discovery of the outer unit, whose config may lack what the test needs, and
// of its own.
func TestCampaignFuzzesATestThatRunsOnlyInItsOwnUnit(t *testing.T) {
	t.Parallel()
	got := nestedUnits(t, fakeTest{Lines: []int{2}, BrokenIn: []int{1}, FailFrom: 4}).run(t)
	got.wantTargets(t, map[string]string{nestedTest: "ran"})
	if c := got.crashers[nestedTest]; !strings.HasPrefix(c.Reproduce, "(cd packages/p && ") {
		t.Errorf("%q does not run in the unit where the test runs", c.Reproduce)
	}
}

func TestCampaignReportsATestThatIsRedInItsOwnUnit(t *testing.T) {
	t.Parallel()
	got := nestedUnits(t, fakeTest{Lines: []int{2}, BrokenIn: []int{1}, FailFrom: 2}).run(t)
	got.wantTargets(t, map[string]string{nestedTest: "failing"})
}

// The reason is read after the copy is gone.
func TestCampaignReasonsDoNotNameTheCopy(t *testing.T) {
	t.Parallel()
	for name, at := range map[string]string{"in the unit": "tests/helper.ts", "above the unit": "../../shared.ts"} {
		for how, hook := range map[string]bool{"file": false, "hook": true} {
			t.Run(name+", "+how, func(t *testing.T) {
				t.Parallel()
				f := fakeUnits(t, []string{"packages/p/"}, withCoverage, map[string]string{nestedTest: fakeFile(t, fakeTest{BrokenIn: []int{1}, BrokenAt: at, Hook: hook})})
				got := campaignCall{campaignFixture: f, scope: adapterkit.Scope{{Path: "packages/p/src/a.ts"}}, budget: time.Minute}.run(t)
				got.wantTargets(t, map[string]string{nestedTest: "not-run"})
				got.wantReason(t, nestedTest, "./nope", filepath.Base(at))
				if x := got.targets[nestedTest]; strings.Contains(x.Reason, "assure-campaign-") {
					t.Errorf("reason %q names the copy", x.Reason)
				}
			})
		}
	}
}

// Discovery that ends early leaves lines unmeasured, so nothing is cached.
func TestCampaignDiscoveryCutShort(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		budget time.Duration
		test   fakeTest
		file   string
		reason string
	}{
		"during a test":         {2 * time.Second, fakeTest{HangIn: 1}, "tests/b.test.ts", lateDiscovery},
		"before the list":       {time.Millisecond, fakeTest{}, "package.json", "the budget ended"},
		"by a file that breaks": {8 * time.Second, fakeTest{BrokenIn: []int{1}}, "tests/b.test.ts", "./nope"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := fakeUnits(t, []string{""}, withCoverage, map[string]string{
				"tests/a.test.ts": fakeFile(t, fakeTest{Lines: []int{2}, FailFrom: 2}), "tests/b.test.ts": fakeFile(t, c.test),
			})
			cache := filepath.Join(t.TempDir(), "coverage")
			got := campaignCall{campaignFixture: f, scope: scopedA, cache: cache, budget: c.budget}.run(t)
			if x := got.targets[c.file]; x.Status != "not-run" || !strings.Contains(x.Reason, c.reason) {
				t.Errorf("targets %v; %s is not run, for a reason that mentions %q", got.targets, c.file, c.reason)
			}
			if x := got.targets["tests/a.test.ts"]; c.budget < 5*time.Second && x.Status == "ran" {
				t.Errorf("%+v ran, though discovery used the whole budget", x)
			}
			wantNoFiles(t, cache, "discovery was incomplete")
		})
	}
}

func TestCampaignWithoutFastCheckIsEnvironment(t *testing.T) {
	t.Parallel()
	f := fakeUnits(t, []string{""}, []string{"@vitest/coverage-v8", "vitest"}, map[string]string{})
	got := campaignCall{campaignFixture: f, scope: scopedA, budget: time.Minute}.run(t)
	if got.Environment == nil || !strings.Contains(got.Environment.Message, "fast-check") || !strings.Contains(got.Environment.Message, "npm ci") {
		t.Fatalf("environment %+v; the message says what is missing and how to install it", got.Environment)
	}
}

func TestCampaignUsageErrorsRunNoTool(t *testing.T) {
	bin, dir := t.TempDir(), t.TempDir()
	marker := filepath.Join(bin, "marker")
	for _, tool := range []string{"git", "node"} {
		exe(t, filepath.Join(bin, tool), "#!/bin/sh\necho \"$0 $*\" >>'"+marker+"'\nexit 1\n")
	}
	t.Setenv("PATH", bin)
	scope := filepath.Join(bin, "scope.json")
	if err := os.WriteFile(scope, []byte(`[{"path":"a.ts"}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	valid := map[string]string{"scope": scope, "budget": "10s", "seed": "1", "out": filepath.Join(dir, "out"), "crashers": filepath.Join(dir, "crashers")}
	campaign := func(flags map[string]string) (code int, stdout, stderr string) {
		args := []string{"campaign"}
		for _, k := range slices.Sorted(maps.Keys(flags)) {
			args = append(args, "--"+k, flags[k])
		}
		var o, e bytes.Buffer
		code = run(args, &o, &e)
		return code, o.String(), e.String()
	}
	for _, bad := range [][2]string{{"budget", "0s"}, {"budget", "soon"}, {"seed", "-1"}, {"scope", filepath.Join(dir, "absent")}, {"out", ""}, {"crashers", ""}} {
		flags := maps.Clone(valid)
		flags[bad[0]] = bad[1]
		if code, stdout, stderr := campaign(flags); code != 2 || stdout != "" || stderr == "" {
			t.Errorf("--%s %q: exit %d, stdout %q, stderr %q; a usage error exits 2 and says why", bad[0], bad[1], code, stdout, stderr)
		}
	}
	wantNoFiles(t, dir, "every campaign was rejected")
	if _, err := os.Stat(marker); err == nil {
		t.Errorf("a rejected campaign ran tools:\n%s", readFile(t, marker))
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

// roundingTS's rare holds for one value in 16,384 and not for 0.
const roundingTS = `export function rare(n: number): boolean {
  return ((Math.imul(n, 0x9e3779b1) + 0x80000000) >>> 0) < 0x40000;
}

export function beside(n: number): number {
  return n + 1;
}
`

const rareLine = 2

var scopedRare = adapterkit.Scope{{Path: "src/rounding.ts", Ranges: [][2]int{{rareLine, rareLine}}}}

func isRare(t *testing.T, s string) bool {
	t.Helper()
	n, err := strconv.ParseUint(s, 10, 32)
	if err != nil {
		t.Fatal(err)
	}
	return (n*2654435761+1<<31)%(1<<32) < 1<<18
}

const recordTS = `import { appendFileSync, readFileSync } from "node:fs";

const counted = new Map<string, number>();

export function record(name: string, value: unknown): void {
  appendFileSync(process.env.RECORD + "/" + name, value + "\n");
}

// Numbers the processes that call it, from 1. Without a coverage cache, 1 is discovery.
export function nth(name: string): number {
  if (!counted.has(name)) {
    record(name + ".processes", "x");
    counted.set(name, readFileSync(process.env.RECORD + "/" + name + ".processes", "utf8").length / 2);
    record(name + ".seeds", process.env.ASSURE_SEED);
  }
  return counted.get(name)!;
}
`

const tsImports = `import fc from "fast-check";
import { afterEach, beforeAll, describe, expect, test } from "vitest";
import { nth, record } from "./record";
import { beside, rare } from "../src/rounding";

const numbers = fc.integer({ min: 0, max: 1e9 });
// Enough inputs in a round to find a rare value within a few rounds, and nearly none in discovery.
const often = (name: string) => ({ numRuns: nth(name) === 1 ? 1 : 20000 });
const neverRare = fc.property(numbers, (n) => {
  if (rare(n)) throw new Error("rare value");
});
`

const setupTS = `import fc from "fast-check";

const seed = Number(process.env.ASSURE_SEED);
if (Number.isInteger(seed)) {
  fc.configureGlobal({ ...fc.readConfigureGlobal(), seed });
}
`

func configTS(options string) string {
	return "import { defineConfig } from \"vitest/config\";\n\nexport default defineConfig({ test: {" + options + "} });\n"
}

const withSetup = `setupFiles: ["./vitest.setup.ts"],`

func tsUnit(prefix, options string, tests map[string]string) map[string]string {
	files := map[string]string{
		prefix + "src/rounding.ts": roundingTS, prefix + "tests/record.ts": recordTS,
		prefix + "vitest.setup.ts": setupTS, prefix + "vitest.config.ts": configTS(options),
	}
	for name, src := range tests {
		files[prefix+name] = src
	}
	return files
}

// realUnits commits units that use the npm-installed tools. Each has its own node_modules of links, so
// that a cache written into it shows. Packages named in without are left out.
func realUnits(t *testing.T, units []string, files map[string]string, without ...string) campaignFixture {
	t.Helper()
	shared := installedModules(t)
	files = maps.Clone(files)
	files[".gitignore"] = "node_modules/\n"
	for _, unit := range units {
		for _, name := range []string{"package.json", "package-lock.json"} {
			files[unit+name] = readFile(t, filepath.Join(nodeFixtureDir, name))
		}
	}
	root := realTempDir(t)
	commitTree(t, root, files)
	for _, unit := range units {
		linkInstalled(t, shared, filepath.Join(root, unit, "node_modules"), without)
	}
	return campaignFixture{root: root}
}

func linkInstalled(t *testing.T, src, dst string, without []string) {
	t.Helper()
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		from, to := filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())
		switch {
		case strings.HasPrefix(e.Name(), ".vite") || slices.Contains(without, filepath.Base(src)+"/"+e.Name()):
		case strings.HasPrefix(e.Name(), "@"):
			linkInstalled(t, from, to, without)
		default:
			if err := os.Symlink(from, to); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// Options that hide the scope from coverage, stop a slow test, or retry a failing one are common in a
// project's config.
const hostileOptions = withSetup + ` testTimeout: 150, hookTimeout: 150, retry: 3, bail: 1,
  coverage: { enabled: true, include: ["lib/**"], exclude: ["src/**"], thresholds: { 100: true }, reportsDirectory: "coverage" } `

func TestCampaignSpendsEachShare(t *testing.T) {
	t.Parallel()
	f := realUnits(t, []string{""}, tsUnit("", hostileOptions, map[string]string{
		"src/pipeline.ts": "import { rare } from \"./rounding\";\n\nexport const run = (n: number) => rare(n);\n",
		"tests/pipeline.test.ts": tsImports + `import { run } from "../src/pipeline";

beforeAll(() => new Promise((done) => setTimeout(done, 200)));
test("runs", async () => {
  fc.assert(fc.property(numbers, (n) => record("pipeline." + nth("pipeline"), run(n) || n)));
  await new Promise((done) => setTimeout(done, 200));
});
`,
		"src/rounding.fuzz.test.ts": "import fc from \"fast-check\";\nimport { test } from \"vitest\";\nimport { beside, rare } from \"./rounding\";\n\ntest(\"beside\", () => fc.assert(fc.property(fc.integer(), (n) => beside(n) !== n || rare === undefined)));\n",
		"tests/imports.test.ts":     tsImports + "test(\"imports\", () => { nth(\"imports\"); fc.assert(fc.property(numbers, () => rare !== undefined)); });\n",
		"tests/example.test.ts":     "import { expect, test } from \"vitest\";\nimport { record } from \"./record\";\nimport { rare } from \"../src/rounding\";\n\ntest(\"example\", () => { record(\"example\", 1); expect(rare(1)).toBe(false); });\n",
		"tests/once.test.ts":        tsImports + "let tries = 0;\ntest(\"once\", () => { rare(1); if (nth(\"once\") > 1 && tries++ === 0) throw new Error(\"first try\"); });\n",
		"tests/stuck.test.ts": tsImports + `test("stuck", () => {
  rare(1);
  if (nth("stuck") > 1) {
    record("stuck.pid", process.pid);
    for (;;);
  }
});
`,
	}))
	rec := t.TempDir()
	got := campaignCall{campaignFixture: f, scope: scopedRare, record: rec, budget: 20 * time.Second, seed: 7}.run(t)
	got.wantTargets(t, map[string]string{"tests/pipeline.test.ts": "ran", "tests/once.test.ts": "ran", "tests/stuck.test.ts": "not-run"})
	got.wantReason(t, "tests/stuck.test.ts", "longer than its share")
	if c := got.crashers["tests/once.test.ts"]; len(got.crashers) != 1 || !c.Reproduced {
		t.Errorf("crashers %+v; no retry hides a failure of once.test.ts", got.crashers)
	}
	if _, err := os.Stat(filepath.Join(rec, "example")); err == nil {
		t.Error("the campaign ran an example-based test")
	}
	if n := len(strings.Fields(readFile(t, filepath.Join(rec, "imports.seeds")))); n != 1 {
		t.Errorf("imports.test.ts, which only imports the scoped file, ran %d times; discovery runs it once", n)
	}
	x, seeds := got.targets["tests/pipeline.test.ts"], strings.Fields(readFile(t, filepath.Join(rec, "pipeline.seeds")))
	fixed := fixedSeed(t, f.root)
	// The last round is killed when the share ends, and may have started by then.
	if rounds := len(seeds) - 1; x.Runs < 2 || x.Runs != rounds && x.Runs != rounds-1 || seeds[0] != fixed || x.FoundBy != "coverage" {
		t.Errorf("%+v with seeds %v; discovery uses %s, and each round counts once", x, seeds, fixed)
	}
	wantFreshSeeds(t, seeds[1:], fixed)
	inputs := numbered(t, rec, "pipeline")
	if len(inputs) < 3 || inputs[1] == inputs[2] || len(strings.Fields(inputs[1])) != 100 {
		t.Errorf("rounds drew\n%.200s\nand\n%.200s; each draws fast-check's 100 inputs, from its own seed", inputs[1], inputs[2])
	}
	if x.Seconds < 5 || x.Seconds > 15 {
		t.Errorf("%s ran for %.1fs; its share is at least 5 seconds", x.Path, x.Seconds)
	}
	checkGone(t, filepath.Join(rec, "stuck.pid"))
}

const (
	quotedUnit = "it's a unit/"
	oddTest    = "$HOME `x` \"q\" 'r' (a|b)? 100% \\d [z]"
)

func TestCampaignFindsCrashers(t *testing.T) {
	t.Parallel()
	name, err := json.Marshal(oddTest)
	if err != nil {
		t.Fatal(err)
	}
	files := tsUnit(quotedUnit, withSetup, map[string]string{
		"tests/[id] (x).test.ts": tsImports + "describe(\"it's|a [b]\", () => { test(" + string(name) + ", () => fc.assert(neverRare, often(\"named\"))); test(\"other\", () => {}); });\n",
		"tests/toplevel.test.ts": tsImports + "fc.assert(neverRare, often(\"toplevel\"));\ntest(\"passes\", () => {});\n",
		"tests/unhandled.test.ts": tsImports + `test("unhandled", async () => {
  rare(1);
  if (nth("unhandled") > 1) void Promise.reject(new Error("nobody waits"));
  await new Promise((done) => setTimeout(done, 50));
});
`,
		"tests/dies.test.ts":  tsImports + "test(\"dies\", () => { rare(1); if (nth(\"dies\") > 1) process.kill(process.pid, \"SIGKILL\"); });\n",
		"tests/flaky.test.ts": tsImports + "test(\"flaky\", () => fc.assert(fc.property(numbers, (n) => !rare(n) && nth(\"flaky\") !== 2)));\n",
	})
	files[quotedUnit+"tests/order.test.ts"] = tsImports + "let dirty = false;\ntest(\"first\", () => { dirty = true; });\ntest(\"second\", () => { rare(1); if (nth(\"order\") > 1 && dirty) throw new Error(\"dirty\"); });\n"
	unseeded := tsUnit("plain/", "", map[string]string{
		"tests/redbeside.test.ts": tsImports + "test(\"red\", () => fc.assert(fc.property(numbers, (n) => beside(n) === n)));\n",
		"tests/unseeded.test.ts":  tsImports + "test(\"unseeded\", () => fc.assert(neverRare, often(\"unseeded\")));\n",
		"tests/red.test.ts":       tsImports + "test(\"red\", () => fc.assert(fc.property(numbers, (n) => rare(n) && n < 0)));\n",
		"tests/broken.test.ts":    tsImports + "import \"./absent\";\ntest(\"broken\", () => {});\n",
	})
	maps.Copy(files, unseeded)
	f := realUnits(t, []string{quotedUnit, "plain/"}, files)
	crashers := filepath.Join(realTempDir(t), "it's a dir")
	relative, err := filepath.Rel(f.root, crashers)
	if err != nil {
		t.Fatal(err)
	}
	cache := filepath.Join(t.TempDir(), "coverage")
	var scope adapterkit.Scope
	for _, unit := range []string{"plain/", quotedUnit} {
		scope = append(scope, adapterkit.ScopeEntry{Path: unit + scopedRare[0].Path, Ranges: scopedRare[0].Ranges})
	}
	got := campaignCall{campaignFixture: f, scope: scope, crashers: relative, cache: cache, budget: 2 * time.Minute, seed: 7}.run(t)
	quoted := quotedUnit + "tests/"
	got.wantTargets(t, map[string]string{
		quoted + "[id] (x).test.ts": "ran", quoted + "toplevel.test.ts": "ran", quoted + "unhandled.test.ts": "ran", quoted + "dies.test.ts": "ran", quoted + "flaky.test.ts": "ran", quoted + "order.test.ts": "ran",
		"plain/tests/unseeded.test.ts": "ran", "plain/tests/red.test.ts": "failing", "plain/tests/broken.test.ts": "not-run",
	})
	got.wantReason(t, "plain/tests/red.test.ts", "red", "Counterexample: [")
	got.wantReason(t, "plain/tests/broken.test.ts", "./absent")
	if files := savedFiles(t, cache); len(files) != 1 || strings.Contains(slices.Collect(maps.Values(files))[0], "plain") {
		t.Errorf("cached %v; only the unit whose every test file loads was measured completely", files)
	}
	if len(got.crashers) != 7 {
		t.Fatalf("crashers for %v, want one for each target that ran", slices.Sorted(maps.Keys(got.crashers)))
	}
	for _, c := range got.crashers {
		wantSaved(t, crashers, c)
		if strings.Contains(c.Counterexample, "assure-campaign-") {
			t.Errorf("%s: counterexample %q names the copy, which is gone when the user reads it", c.Path, c.Counterexample)
		}
	}
	checkOtherFailures(t, got)
	named := got.crashers[quoted+"[id] (x).test.ts"]
	if !strings.HasPrefix(named.Counterexample, "it's|a [b] > "+oddTest+"\n") {
		t.Errorf("counterexample %q does not start with the failing test's name", named.Counterexample)
	}
	t.Run("named test reproduces", func(t *testing.T) { t.Parallel(); wantReproduces(t, f, named, "named") })
	t.Run("file reproduces", func(t *testing.T) {
		t.Parallel()
		wantReproduces(t, f, got.crashers[quoted+"toplevel.test.ts"], "toplevel")
	})
}

func checkOtherFailures(t *testing.T, got campaignResult) {
	t.Helper()
	quoted := quotedUnit + "tests/"
	for file, text := range map[string]string{"unhandled.test.ts": "nobody waits", "dies.test.ts": "dies\n"} {
		if c := got.crashers[quoted+file]; !c.Reproduced || c.Note != "" || !strings.Contains(c.Counterexample, text) {
			t.Errorf("%+v; it fails the same way when replayed, and its text mentions %q", c, text)
		}
	}
	// The command runs only the failing test, so one that needs another first does not fail again.
	for _, file := range []string{"flaky.test.ts", "order.test.ts"} {
		if c := got.crashers[quoted+file]; c.Reproduced || !strings.Contains(c.Note, "passed when it was replayed") {
			t.Errorf("%+v; it passed when it was replayed", c)
		}
	}
	c := got.crashers["plain/tests/unseeded.test.ts"]
	if c.Reproduced || !strings.Contains(c.Note, "setup file must read ASSURE_SEED") || !regexp.MustCompile(`used seed -?\d+`).MatchString(c.Note) {
		t.Errorf("%+v; the note says the setup file must read ASSURE_SEED, and gives the seed fast-check used", c)
	}
	if m := drawnValue.FindStringSubmatch(c.Counterexample); m == nil || !isRare(t, m[1]) {
		t.Errorf("counterexample %q is not a rare value", c.Counterexample)
	}
}

var drawnValue = regexp.MustCompile(`Counterexample: \[(\d+)\]`)

// wantReproduces runs a crasher's command as a user would, from the manifest root, and wants it to
// fail on the reported input.
func wantReproduces(t *testing.T, f campaignFixture, c adapterproto.Crasher, name string) {
	t.Helper()
	if !c.Reproduced || c.Note != "" {
		t.Errorf("%+v; it fails on every replay of its seed", c)
	}
	value := drawnValue.FindStringSubmatch(c.Counterexample)
	if value == nil || !isRare(t, value[1]) {
		t.Fatalf("counterexample %q is not a rare value", c.Counterexample)
	}
	rec := t.TempDir()
	// Only the first process of all tries a single input.
	writeTree(t, rec, map[string]string{name + ".processes": "x\n"})
	cmd := exec.CommandContext(t.Context(), "sh", "-c", c.Reproduce)
	cmd.Dir = f.root
	cmd.Env = append(cleanEnv(), "RECORD="+rec, "TMPDIR="+t.TempDir(), "NO_COLOR=1")
	out, err := cmd.CombinedOutput()
	if ee, ok := errors.AsType[*exec.ExitError](err); !ok || ee.ExitCode() != 1 {
		t.Fatalf("%s\n%v; vitest exits 1 when a test fails\n%s", c.Reproduce, err, out)
	}
	if !strings.Contains(string(out), value[0]) {
		t.Errorf("%s\ndid not fail on %s:\n%s", c.Reproduce, value[0], out)
	}
}

func TestCampaignRunsRealVitestWithoutCoverage(t *testing.T) {
	t.Parallel()
	fails := func(name string) string {
		return strings.ReplaceAll(strings.ReplaceAll(tsImports, "\"./record", "\"../tests/record"), "../src/", "./") +
			"test(\"fails\", () => fc.assert(fc.property(numbers, (n) => !rare(n) && nth(\"" + name + "\") === 1)));\n"
	}
	f := realUnits(t, []string{""}, tsUnit("", withSetup+` coverage: { enabled: true, thresholds: { 100: true } } `, map[string]string{
		"src/rounding.fuzz.test.ts": fails("paired"), "src/other.test.ts": fails("other"),
	}), "@vitest/coverage-v8")
	got := campaignCall{campaignFixture: f, scope: scopedRare, budget: time.Minute, seed: 7}.run(t)
	got.wantTargets(t, map[string]string{"src/rounding.fuzz.test.ts": "ran"})
	if x, c := got.targets["src/rounding.fuzz.test.ts"], got.crashers["src/rounding.fuzz.test.ts"]; x.FoundBy != "name" || !c.Reproduced {
		t.Errorf("%+v\n%+v", x, c)
	}
}

// Vitest runs every file whose path starts with, or contains, the one it is given.
func TestCampaignRunsOnlyTheNamedFile(t *testing.T) {
	t.Parallel()
	example := "import { expect, test } from \"vitest\";\nimport { rare } from \"%ssrc/rounding\";\n\ntest(\"example\", () => expect(rare(1)).toBe(%s));\n"
	f := realUnits(t, []string{""}, tsUnit("", withSetup, map[string]string{
		"rounding.test.ts":       "import fc from \"fast-check\";\nimport { test } from \"vitest\";\nimport { beside } from \"./src/rounding\";\n\ntest(\"beside\", () => fc.assert(fc.property(fc.integer(), (n) => beside(n) !== n)));\n",
		"tests/rounding.test.ts": fmt.Sprintf(example, "../", "false"),
		"tests/x.test.ts":        tsImports + "test(\"x\", () => fc.assert(fc.property(numbers, (n) => !rare(n) && nth(\"x\") < 3)));\n",
		"tests/x.test.tsx":       fmt.Sprintf(example, "../", "true"),
	}))
	got := campaignCall{campaignFixture: f, scope: scopedRare, budget: 15 * time.Second, seed: 7}.run(t)
	if x, ok := got.targets["rounding.test.ts"]; ok {
		t.Errorf("%+v; the property misses the scope, which only tests/rounding.test.ts reaches", x)
	}
	if x := got.targets["tests/x.test.ts"]; x.Status != "ran" {
		t.Errorf("%+v; the property passes, and only tests/x.test.tsx fails", x)
	}
}

func TestCampaignInAUnitWithProjects(t *testing.T) {
	t.Parallel()
	project := func(name string) string {
		return fmt.Sprintf(`{ test: { name: %q, env: { PROJECT: %[1]q }, hookTimeout: 150, setupFiles: ["./vitest.setup.ts"], include: ["tests/%s*.test.ts"] } }`, name, map[string]string{"one": "", "two": "p"}[name])
	}
	f := realUnits(t, []string{""}, tsUnit("", " projects: ["+project("one")+", "+project("two")+"] ", map[string]string{
		"tests/p.test.ts":    tsImports + "test(\"p\", () => fc.assert(fc.property(numbers, (n) => !rare(n) && (process.env.PROJECT === \"one\" || nth(\"p\") < 3))));\n",
		"tests/hook.test.ts": tsImports + "beforeAll(() => new Promise((done) => setTimeout(done, nth(\"hook\") === 1 ? 0 : 400)));\ntest(\"hook\", () => fc.assert(fc.property(numbers, (n) => !rare(n) && nth(\"hook\") < 3)));\n",
	}))
	got := campaignCall{campaignFixture: f, scope: scopedRare, budget: 20 * time.Second, seed: 7}.run(t)
	if c, ok := got.crashers["tests/p.test.ts"]; !ok || !c.Reproduced {
		t.Errorf("%+v, crasher %+v; the property fails in the second project", got.targets["tests/p.test.ts"], c)
	}
	if c := got.crashers["tests/hook.test.ts"]; !strings.Contains(c.Counterexample, "Counterexample: [") {
		t.Errorf("%+v, crasher %+v; the property fails, and vitest's hook timeouts are off in a campaign", got.targets["tests/hook.test.ts"], c)
	}
}

// A hook of a describe block that fails leaves no message in vitest's JSON report.
func TestCampaignSaysWhyAHookFailed(t *testing.T) {
	t.Parallel()
	f := realUnits(t, []string{""}, tsUnit("", withSetup, map[string]string{
		"tests/hook.test.ts": tsImports + "describe(\"outer\", () => describe(\"d\", () => { beforeAll(() => { throw new Error(\"no database\"); }); test(\"t\", () => { rare(1); }); }));\n",
	}))
	got := campaignCall{campaignFixture: f, scope: scopedRare, budget: 10 * time.Second, seed: 7}.run(t)
	got.wantTargets(t, map[string]string{"tests/hook.test.ts": "not-run"})
	got.wantReason(t, "tests/hook.test.ts", "no database")
}

func TestCampaignFindsALateHookFailureInRealVitest(t *testing.T) {
	t.Parallel()
	f := realUnits(t, []string{""}, tsUnit("", withSetup, map[string]string{
		"tests/late.test.ts": tsImports + "import { afterAll } from \"vitest\";\ndescribe(\"d\", () => { afterAll(() => { if (nth(\"late\") > 3) throw new Error(\"leaked handle\"); }); test(\"t\", () => { rare(1); }); });\n",
	}))
	got := campaignCall{campaignFixture: f, scope: scopedRare, budget: 30 * time.Second, seed: 7}.run(t)
	got.wantTargets(t, map[string]string{"tests/late.test.ts": "ran"})
	if x, c := got.targets["tests/late.test.ts"], got.crashers["tests/late.test.ts"]; x.Runs != 3 || !c.Reproduced || c.Counterexample != "Error: leaked handle" {
		t.Errorf("%+v, crasher %+v; the hook fails in round 3 and when replayed", x, c)
	}
}

// Only the inner unit's config has the setup file. Run there, the command draws the reported inputs.
func TestCampaignReproducesANestedUnitsFailure(t *testing.T) {
	t.Parallel()
	files := tsUnit("", "", nil)
	// Both units run the test once to discover it, so the first two processes must pass.
	maps.Copy(files, tsUnit("packages/p/", withSetup, map[string]string{"tests/p.test.ts": tsImports + "test(\"p\", () => fc.assert(neverRare, { numRuns: nth(\"p\") <= 2 ? 1 : 20000 }));\n"}))
	f := realUnits(t, []string{"", "packages/p/"}, files)
	got := campaignCall{campaignFixture: f, scope: adapterkit.Scope{{Path: "src/rounding.ts"}, {Path: "packages/p/src/rounding.ts"}}, budget: 30 * time.Second, seed: 7}.run(t)
	got.wantTargets(t, map[string]string{nestedTest: "ran"})
	if c := got.crashers[nestedTest]; !c.Reproduced {
		t.Errorf("%+v; the test's own unit reads ASSURE_SEED", c)
	}
}

func TestCampaignRunsASymlinkedTestFile(t *testing.T) {
	t.Parallel()
	f := realUnits(t, []string{""}, tsUnit("", withSetup, map[string]string{
		"tests/shared.ts": tsImports + "test(\"shared\", () => fc.assert(fc.property(numbers, (n) => !rare(n) && nth(\"shared\") === 1)));\n",
	}))
	if err := os.Symlink("shared.ts", filepath.Join(f.root, "tests", "link.test.ts")); err != nil {
		t.Fatal(err)
	}
	got := campaignCall{campaignFixture: f, scope: scopedRare, budget: 30 * time.Second, seed: 7}.run(t)
	if len(got.Targets) != 1 || got.Targets[0].Status != "ran" || len(got.Crashers) != 1 {
		t.Errorf("targets %+v, crashers %+v; vitest runs link.test.ts, whose property reaches the scope", got.Targets, got.Crashers)
	}
}
