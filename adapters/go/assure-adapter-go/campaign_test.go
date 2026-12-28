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
	"sync"
	"testing"
	"time"

	"github.com/hello-world-bfree/assure/internal/adapterkit"
	"github.com/hello-world-bfree/assure/internal/adapterproto"
	"github.com/hello-world-bfree/assure/schemas"
)

const asAdapter = "ASSURE_TEST_AS_ADAPTER"

// TestMain lets a test run this binary as the adapter. Building the adapter with go build instead
// would lose -race and any -overlay the tests were started with.
func TestMain(m *testing.M) {
	if os.Getenv(asAdapter) != "" {
		main()
	}
	os.Exit(m.Run())
}

var rapidRequirement = sync.OnceValues(func() ([]string, error) {
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Version}} {{.Sum}} {{.GoModSum}}", rapidPath).Output()
	f := strings.Fields(string(out))
	if err == nil && len(f) != 3 {
		err = fmt.Errorf("go list -m %s printed %q", rapidPath, out)
	}
	return f, err
})

// rapidMod returns the go.mod and go.sum of a module that uses this repository's rapid version, so
// that the module cache already holds it.
func rapidMod(t *testing.T, module, extra string) (mod, sum string) {
	t.Helper()
	r, err := rapidRequirement()
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("module %s\n\ngo 1.26\n\nrequire %s %s\n%s", module, rapidPath, r[0], extra),
		fmt.Sprintf("%[1]s %[2]s %[3]s\n%[1]s %[2]s/go.mod %[4]s\n", rapidPath, r[0], r[1], r[2])
}

// campaignModule commits files with fixed dates: discovery's seed comes from HEAD, so a commit made
// at the current time would give each test run a different one.
func campaignModule(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := committedModule(t, files)
	cmd := exec.CommandContext(t.Context(), "git", "-c", "user.email=t@t", "-c", "user.name=t", "-c", "commit.gpgsign=false",
		"commit", "-q", "--amend", "--reset-author", "--no-edit")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_DATE=1700000000 +0000", "GIT_COMMITTER_DATE=1700000000 +0000")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git commit --amend: %v\n%s", err, out)
	}
	return dir
}

type campaignCall struct {
	root, scope, crashers, cache, goCache string
	budget                                time.Duration
	seed                                  uint64
	env                                   []string
}

// command prepares the adapter process. tmp is its private temporary directory.
func (c campaignCall) command(t *testing.T) (cmd *exec.Cmd, tmp string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if c.crashers == "" {
		c.crashers = filepath.Join(t.TempDir(), "crashers")
	}
	args := []string{"campaign", "--scope", c.scope, "--budget", c.budget.String(), "--seed", strconv.FormatUint(c.seed, 10),
		"--out", filepath.Join(t.TempDir(), "out"), "--crashers", c.crashers}
	if c.cache != "" {
		args = append(args, "--coverage-cache", c.cache)
	}
	if c.goCache == "" {
		c.goCache = ownFuzzCache(t)
	}
	tmp = t.TempDir()
	cmd = exec.CommandContext(t.Context(), exe, args...)
	cmd.Dir = c.root
	// Go's fuzzer starts GOMAXPROCS workers, and several of these campaigns run at once.
	cmd.Env = append(cleanEnv(), asAdapter+"=1", "TMPDIR="+tmp, "GOCACHE="+c.goCache, "GOMAXPROCS=4")
	cmd.Env = append(cmd.Env, c.env...)
	return cmd, tmp
}

var goBuildCache = sync.OnceValues(func() (string, error) {
	out, err := exec.Command("go", "env", "GOCACHE").Output()
	return strings.TrimSpace(string(out)), err
})

// ownFuzzCache returns a GOCACHE that shares the real one's build results but not its fuzz corpus,
// where inputs an earlier run of these tests generated would do part of the fuzzer's work.
func ownFuzzCache(t *testing.T) string {
	t.Helper()
	shared, err := goBuildCache()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for i := range 256 {
		sub := fmt.Sprintf("%02x", i)
		if err := os.MkdirAll(filepath.Join(shared, sub), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(shared, sub), filepath.Join(dir, sub)); err != nil {
			t.Fatal(err)
		}
	}
	// Without the time of the last trim, go would scan the whole shared cache for old entries.
	writeFiles(t, dir, map[string]string{"trim.txt": strconv.FormatInt(time.Now().Unix(), 10)})
	return dir
}

func cleanEnv() []string {
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "RAPID_") })
	return append(env, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
}

func (c campaignCall) run(t *testing.T) campaignResult {
	t.Helper()
	cmd, tmp := c.command(t)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	start := time.Now()
	if err := cmd.Run(); err != nil {
		t.Fatalf("campaign: %v\n%s", err, stderr.String())
	}
	t.Logf("campaign took %s of its %s budget\n%s", time.Since(start).Round(time.Millisecond), c.budget, stdout.String())
	if over := time.Since(start) - c.budget; over > 10*time.Second {
		t.Errorf("campaign ran %s past its budget although no target was still failing at the end of it", over)
	}
	if left, err := os.ReadDir(tmp); err != nil || len(left) > 0 {
		t.Errorf("campaign left %v in the temporary directory (%v)", left, err)
	}
	return decodeCampaign(t, stdout.Bytes())
}

type campaignResult struct {
	adapterproto.Campaign
	targets  map[string]adapterproto.CampaignTarget
	crashers map[string]adapterproto.Crasher
}

// decodeCampaign applies the checks assure itself makes of a response, and keys its entries by name.
func decodeCampaign(t *testing.T, raw []byte) campaignResult {
	t.Helper()
	if vs, err := schemas.Validate(schemas.AdapterCampaign, raw); err != nil || len(vs) > 0 {
		t.Fatalf("campaign response invalid: %v %v\n%s", err, vs, raw)
	}
	res := campaignResult{targets: map[string]adapterproto.CampaignTarget{}, crashers: map[string]adapterproto.Crasher{}}
	type id struct{ path, name string }
	seen := map[id]bool{}
	if err := json.Unmarshal(raw, &res.Campaign); err != nil {
		t.Fatal(err)
	}
	for _, x := range res.Targets {
		if seen[id{x.Path, x.Name}] {
			t.Fatalf("target %s in %s is listed twice; assure rejects such a response", x.Name, x.Path)
		}
		if x.FoundBy != "coverage" {
			t.Errorf("%s: found_by %q; Go coverage ships with the toolchain, so targets are never paired by name", x.Name, x.FoundBy)
		}
		seen[id{x.Path, x.Name}], res.targets[x.Name] = true, x
	}
	for _, x := range res.Crashers {
		if _, dup := res.crashers[x.Target]; dup {
			t.Fatalf("%s has two crashers; a target stops at its first failure", x.Target)
		}
		if tgt := res.targets[x.Target]; tgt.Status != "ran" || tgt.Path != x.Path {
			t.Fatalf("crasher for %s in %s, whose target entry is %+v; assure rejects a crasher whose target did not run", x.Target, x.Path, tgt)
		}
		res.crashers[x.Target] = x
	}
	return res
}

func (r campaignResult) names() []string { return slices.Sorted(maps.Keys(r.targets)) }

// treeState is every file outside .git with its mode and content, and git's own view.
func treeState(t *testing.T, dir string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", "status", "--porcelain", "--ignored", "-uall")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	b.Write(out)
	err = filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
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
		fmt.Fprintf(&b, "%s %s", info.Mode(), p)
		if e.Type().IsRegular() {
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			fmt.Fprintf(&b, " %q", data)
		}
		b.WriteByte('\n')
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// reproduce runs a crasher's command as a user would, from the manifest root, and returns what the
// failing command printed.
func reproduce(t *testing.T, root string, c adapterproto.Crasher) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "sh", "-c", c.Reproduce)
	cmd.Dir = root
	cmd.Env = cleanEnv()
	out, err := cmd.CombinedOutput()
	if _, ok := errors.AsType[*exec.ExitError](err); !ok {
		t.Fatalf("%s: the reproduce command did not fail (%v); it must fail on the reported counterexample\n%s\n%s", c.Target, err, c.Reproduce, out)
	}
	if !strings.Contains(string(out), "--- FAIL: "+c.Target) {
		t.Fatalf("%s: the reproduce command failed, but not in the target\n%s\n%s", c.Target, c.Reproduce, out)
	}
	return string(out)
}

func readLines(t *testing.T, file string) []string {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return strings.Fields(string(data))
}

func wantTarget(t *testing.T, r campaignResult, name, path, status string) adapterproto.CampaignTarget {
	t.Helper()
	got, ok := r.targets[name]
	if !ok {
		t.Fatalf("%s is not reported; targets are %v", name, r.names())
	}
	if got.Path != path || got.Status != status {
		t.Fatalf("%s: got %s in %s (%s), want %s in %s", name, got.Status, got.Path, got.Reason, status, path)
	}
	return got
}

const calcSrc = `package calc

func Scoped(n uint64) uint64 {
	return n + 1
}

func Beside(n uint64) uint64 {
	return n + 2
}
`

const calcTestSrc = `package calc

import "testing"

func FuzzBeside(f *testing.F) {
	f.Add(uint64(1))
	f.Fuzz(func(t *testing.T, n uint64) { Beside(n) })
}
`

const coreSrc = `package core

// Rare holds for about one value in 100,000, and for none below 99,999: the 100 values drawn
// during discovery miss it, and a round of a few hundred thousand does not.
func Rare(v uint64) bool { return v%100003 == 99999 }

func Width(b []byte) int { return len(b) }

// Magic has one bad input in 2^24. The fuzzer finds it by keeping each input that gets one
// comparison further, which needs coverage counters in the test binary.
func Magic(b []byte) {
	if len(b) == 3 && b[0] == 'F' {
		if b[1] == 'U' {
			if b[2] == 'Z' {
				panic("magic")
			}
		}
	}
}
`

const widthBug = `func Width(b []byte) int {
	if len(b) >= 3 {
		panic("too wide")
	}
	return len(b)
}
`

// The targets that use up their share are in the first file by name. Shares are handed out in that
// order, so the targets that end early leave their time unused instead of passing it on to these.
const passingSrc = `//go:build !neverset

package sys

import (
	"fmt"
	"os"
	"testing"
	"time"

	"example.com/app/core"
	"example.com/calc"
	prop "pgregory.net/rapid"
)

func appendTo(t *testing.T, file, s string) {
	f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(s); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// process counts the processes that have run the test in this copy: 1 is discovery.
func process(t *testing.T) int {
	file := t.Name() + ".processes"
	appendTo(t, file, "x")
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return len(data)
}

var fuzzed int

// tallyFuzz keeps a count of this worker process's inputs, short of the last thousand.
func tallyFuzz(t *testing.T) {
	dir := os.Getenv("FUZZ_TALLY")
	if fuzzed++; dir == "" || fuzzed%1000 != 0 {
		return
	}
	if err := os.WriteFile(fmt.Sprint(dir, "/", os.Getpid()), []byte(fmt.Sprint(fuzzed)), 0o644); err != nil {
		t.Fatal(err)
	}
}

func FuzzPassing(f *testing.F) {
	f.Add(uint64(1))
	f.Fuzz(func(t *testing.T, n uint64) {
		tallyFuzz(t)
		if calc.Scoped(n)%2 == 0 {
			t.Skip("one input skipped is not a skipped target")
		}
	})
}

func TestPassing(t *testing.T) {
	checks := 0
	check := prop.MakeCheck(func(t *prop.T) {
		calc.Scoped(prop.Uint64().Draw(t, "n"))
		checks++
	})
	t.Run("one", check)
	t.Run("two", check)
	t.Run("three", func(t *testing.T) { t.Skip("one subtest skipped is not a skipped target") })
	appendTo(t, os.Getenv("TALLY"), fmt.Sprintln(checks))
}

func TestSlow(t *testing.T) {
	n := process(t)
	prop.Check(t, func(t *prop.T) {
		core.Rare(prop.Uint64().Draw(t, "v"))
		if n > 1 {
			time.Sleep(time.Hour)
		}
	})
}
`

const crashingSrc = `package sys

import (
	"flag"
	"testing"

	"example.com/app/core"
	"pgregory.net/rapid"
)

func rare(t *rapid.T) {
	if v := rapid.Uint64Range(0, 1<<40).Draw(t, "v"); core.Rare(v) {
		t.Fatalf("rare value %d", v)
	}
}

func FuzzCrash(f *testing.F) {
	f.Add([]byte("a"))
	f.Fuzz(func(t *testing.T, b []byte) { core.Width(b) })
}

func TestCrash(t *testing.T) { rapid.Check(t, func(t *rapid.T) { rare(t) }) }

func TestSeedOnly(t *testing.T) {
	if err := flag.Set("rapid.nofailfile", "true"); err != nil {
		t.Fatal(err)
	}
	rapid.Check(t, func(t *rapid.T) { rare(t) })
}

// The first round fails and shrinks to 0. The replay passes on 0 but would fail on nearly any other
// value, so it must check only the saved one.
func TestFlaky(t *testing.T) {
	n := process(t)
	rapid.Check(t, func(t *rapid.T) {
		v := rapid.Uint64().Draw(t, "v")
		core.Rare(v)
		if n == 2 || n > 2 && v != 0 {
			t.Fatalf("process %d failed on %d", n, v)
		}
	})
}

// From the second process on, every draw fails, and nothing smaller than twenty zeros can.
func TestManyDraws(t *testing.T) {
	n := process(t)
	rapid.Check(t, func(t *rapid.T) {
		vs := rapid.SliceOfN(rapid.Uint64(), 20, 60).Draw(t, "vs")
		core.Rare(vs[0])
		if n > 1 {
			t.Fatalf("drew %v", vs)
		}
	})
}

func FuzzSkips(f *testing.F) {
	core.Rare(1)
	f.Skip("needs a database")
	f.Fuzz(func(t *testing.T, b []byte) {})
}

func TestSkips(t *testing.T) {
	core.Rare(1)
	t.Skip("needs a database")
	rapid.Check(t, func(t *rapid.T) {})
}

// TestRed reaches no scoped line.
func TestRed(t *testing.T) { rapid.Check(t, func(t *rapid.T) { t.Fatalf("always red") }) }

func TestExample(t *testing.T) {
	if core.Rare(1) {
		t.Fatal("1 is not rare")
	}
}

func TestThroughHelper(t *testing.T) { throughHelper(t) }

func throughHelper(t *testing.T) { rapid.Check(t, func(t *rapid.T) { core.Rare(1) }) }
`

// guidedSrc is the last file by name, so its target gets all the time the others leave. On a slow machine an
// equal share was too short for the fuzzer to find three bytes one after another.
const guidedSrc = `package sys

import (
	"testing"

	"example.com/app/core"
)

func FuzzGuided(f *testing.F) {
	f.Add([]byte("000"))
	f.Fuzz(func(t *testing.T, b []byte) { core.Magic(b) })
}
`

const excludedSrc = `//go:build neverset

package sys

import "testing"

func FuzzExcluded(f *testing.F) { f.Fuzz(func(t *testing.T, b []byte) {}) }
`

const brokenSrc = `package broken

import "testing"

func FuzzBroken(f *testing.F) { undefinedHelper(f) }
`

// systemModules has its manifest root, unit, below the git top-level, and two modules below that. One of those
// uses a third that lies outside the manifest root.
// The bug FuzzCrash finds and the files holding the other targets are not committed.
func systemModules(t *testing.T) string {
	t.Helper()
	mod, sum := rapidMod(t, "example.com/app", "\nrequire (\n\texample.com/calc v0.0.0\n\texample.com/shared v0.0.0\n)\n\nreplace (\n\texample.com/calc => ../calc\n\texample.com/shared => ../../shared\n)\n")
	top := campaignModule(t, map[string]string{
		".gitignore":                                 "*.ignored\n",
		"unit/calc/go.mod":                           "module example.com/calc\n\ngo 1.26\n",
		"unit/calc/calc.go":                          calcSrc,
		"unit/calc/calc_test.go":                     calcTestSrc,
		"unit/app/go.mod":                            mod,
		"unit/app/go.sum":                            sum,
		"unit/app/core/core.go":                      coreSrc,
		"unit/app/core/shared.go":                    "package core\n\nimport \"example.com/shared\"\n\nconst N = shared.N\n",
		"shared/go.mod":                              "module example.com/shared\n\ngo 1.26\n",
		"shared/shared.go":                           "package shared\n\nconst N = 1\n",
		"unit/app/sys/a_test.go":                     passingSrc,
		"unit/app/sys/excluded_test.go":              excludedSrc,
		"unit/app/sys/testdata/fuzz/FuzzCrash/00old": "go test fuzz v1\n[]byte(\"ok\")\n",
		"unit/app/broken/broken_test.go":             brokenSrc,
	})
	writeFiles(t, top, map[string]string{
		"unit/app/core/core.go":       strings.Replace(coreSrc, "func Width(b []byte) int { return len(b) }\n", widthBug, 1),
		"unit/app/sys/crash_test.go":  crashingSrc,
		"unit/app/sys/guided_test.go": guidedSrc,
		"unit/app/sys/data.ignored":   "x\n",
	})
	return filepath.Join(top, "unit")
}

const passingFile, crashingFile, guidedFile = "app/sys/a_test.go", "app/sys/crash_test.go", "app/sys/guided_test.go"

func TestCampaign(t *testing.T) {
	if os.Getenv("ASSURE_SKIP_TIMED") != "" {
		t.Skip("needs a machine fast enough for every target to get its share of the budget; mise run release-check runs it")
	}
	t.Parallel()
	root := systemModules(t)
	before := treeState(t, filepath.Dir(root))
	tally := filepath.Join(t.TempDir(), "tally")
	crashers := filepath.Join(t.TempDir(), "it's a dir")
	cache := filepath.Join(t.TempDir(), "coverage")
	fuzzTally := t.TempDir()
	goCache := ownFuzzCache(t)
	got := campaignCall{
		root: root, goCache: goCache, crashers: crashers, cache: cache, budget: 75 * time.Second, seed: 7, env: []string{"TALLY=" + tally, "FUZZ_TALLY=" + fuzzTally},
		scope: writeScope(t, adapterkit.Scope{{Path: "app/core/core.go"}, {Path: "calc/calc.go", Ranges: [][2]int{{4, 4}}}}),
	}.run(t)

	if after := treeState(t, filepath.Dir(root)); after != before {
		t.Errorf("the campaign changed the work tree:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	t.Run("selection", func(t *testing.T) {
		want := []string{"FuzzBroken", "FuzzCrash", "FuzzGuided", "FuzzPassing", "FuzzSkips", "TestCrash", "TestFlaky", "TestManyDraws", "TestPassing", "TestRed", "TestSeedOnly", "TestSkips", "TestSlow"}
		if !slices.Equal(got.names(), want) {
			t.Fatalf("targets %v, want %v; a target counts when it runs a scoped line in any package or module, "+
				"FuzzBeside runs only other lines of a scoped file, TestExample is not generated, TestThroughHelper reaches rapid through a helper, and build constraints exclude FuzzExcluded", got.names(), want)
		}
	})
	t.Run("passing fuzz target", func(t *testing.T) { checkPassingFuzz(t, got, fuzzTally) })
	t.Run("passing property", func(t *testing.T) { checkPassingProperty(t, got, readLines(t, tally)) })
	t.Run("not run", func(t *testing.T) { checkSettled(t, got) })
	t.Run("coverage not cached", func(t *testing.T) {
		if files, err := os.ReadDir(cache); err == nil && len(files) > 0 {
			t.Fatalf("cached %v although FuzzBroken's coverage is unknown; the next campaign would never mention it", files)
		}
	})
	t.Run("crashers", func(t *testing.T) { checkCrashers(t, got) })
	t.Run("fuzz crasher", func(t *testing.T) { checkFuzzCrasher(t, root, crashers, got.crashers["FuzzCrash"]) })
	t.Run("minimized draws", func(t *testing.T) {
		want := "drew [" + strings.TrimSpace(strings.Repeat("0 ", 20)) + "]"
		if c := got.crashers["TestManyDraws"].Counterexample; !strings.Contains(c, want) {
			t.Errorf("counterexample %q; the smallest failing case is 20 zeros, and shrinking to it takes milliseconds", c)
		}
	})
	t.Run("corpus kept for the next campaign", func(t *testing.T) {
		if files, err := os.ReadDir(filepath.Join(goCache, "fuzz/example.com/app/sys/FuzzGuided")); err != nil || len(files) == 0 {
			t.Fatalf("generated inputs %v (%v); go test -fuzz keeps them in this directory of its cache and starts from them", files, err)
		}
	})
	for _, name := range []string{"TestCrash", "TestSeedOnly"} {
		t.Run(name, func(t *testing.T) { checkRareCrasher(t, root, crashers, got.crashers[name]) })
	}
}

func checkPassingFuzz(t *testing.T, got campaignResult, tally string) {
	x := wantTarget(t, got, "FuzzPassing", passingFile, "ran")
	if x.Runs != 1 || x.Inputs == nil || *x.Inputs < 1000 {
		t.Fatalf("got %+v; a passing fuzz target is one run, with the inputs the fuzzer counted", x)
	}
	workers, err := filepath.Glob(filepath.Join(tally, "*"))
	if err != nil || len(workers) == 0 {
		t.Fatalf("no worker counted its inputs (%v)", err)
	}
	counted := int64(0)
	for _, w := range workers {
		n, err := strconv.ParseInt(readLines(t, w)[0], 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		counted += n
	}
	// The fuzzer's own count, printed every 3 seconds and at the end, need not match exactly.
	if ratio := float64(*x.Inputs) / float64(counted); ratio < 0.8 || ratio > 1.2 {
		t.Fatalf("reported %d inputs; the target's workers counted %d", *x.Inputs, counted)
	}
	if x.Seconds < 4 {
		t.Fatalf("ran for %.1fs; its share is at least 5 seconds", x.Seconds)
	}
}

// checkPassingProperty compares the report with the property's own count of its checks, one line per
// process, the first from discovery.
func checkPassingProperty(t *testing.T, got campaignResult, tally []string) {
	x := wantTarget(t, got, "TestPassing", passingFile, "ran")
	var rounds []int64
	for _, l := range tally {
		n, err := strconv.ParseInt(l, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		rounds = append(rounds, n)
	}
	if len(rounds) < 3 {
		t.Fatalf("the property finished in %d processes, want discovery and at least two rounds", len(rounds))
	}
	rounds = rounds[1:]
	// The last round may have written its tally and been killed before it exited.
	if x.Runs != len(rounds) && x.Runs != len(rounds)-1 || x.Inputs == nil {
		t.Fatalf("got %+v; the property completed %d rounds", x, len(rounds))
	}
	sum := int64(0)
	for _, n := range rounds[:x.Runs] {
		sum += n
	}
	if *x.Inputs != sum {
		t.Fatalf("reported %d inputs in %d runs; the property checked %d in them", *x.Inputs, x.Runs, sum)
	}
	if first := rounds[0]; first != 200 || slices.Max(rounds) < 10*first {
		t.Fatalf("rounds checked %v inputs; the first uses rapid's default of 100 for each of two properties, and later ones grow to fill the share", rounds)
	}
}

func checkSettled(t *testing.T, got campaignResult) {
	for name, c := range map[string]struct{ path, status, reason string }{
		"TestSlow":   {passingFile, "not-run", "longer than its share"},
		"FuzzSkips":  {crashingFile, "not-run", "skips itself"},
		"TestSkips":  {crashingFile, "not-run", "skips itself"},
		"FuzzBroken": {"app/broken/broken_test.go", "not-run", "undefinedHelper"},
		"TestRed":    {crashingFile, "failing", "always red"},
	} {
		if x := wantTarget(t, got, name, c.path, c.status); !strings.Contains(x.Reason, c.reason) {
			t.Errorf("%s: reason %q does not mention %q", name, x.Reason, c.reason)
		}
	}
}

func checkCrashers(t *testing.T, got campaignResult) {
	if names := slices.Sorted(maps.Keys(got.crashers)); !slices.Equal(names, []string{"FuzzCrash", "FuzzGuided", "TestCrash", "TestFlaky", "TestManyDraws", "TestSeedOnly"}) {
		t.Fatalf("crashers for %v", names)
	}
	for name, c := range got.crashers {
		file := crashingFile
		if name == "FuzzGuided" {
			file = guidedFile
		}
		if c.Path != file || c.Reproduced != (name != "TestFlaky") {
			t.Errorf("%s in %s: reproduced %v; only TestFlaky passes when its input is replayed", name, c.Path, c.Reproduced)
		}
		if !strings.Contains(c.Reproduce, "go -C app test ") {
			t.Errorf("%s: %s; from the manifest root, go finds the module only through -C", name, c.Reproduce)
		}
		if (c.File == "") != (name == "TestSeedOnly") {
			t.Errorf("%s: saved file %q; every tool but TestSeedOnly's rapid wrote one", name, c.File)
		}
	}
}

var corpusBytes = regexp.MustCompile(`^go test fuzz v1\n\[\]byte\((".*")\)\n?$`)

func checkFuzzCrasher(t *testing.T, root, crashers string, c adapterproto.Crasher) {
	saved, err := os.ReadFile(filepath.Join(crashers, filepath.FromSlash(c.File)))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(saved)) != c.Counterexample {
		t.Errorf("saved %q, reported %q", saved, c.Counterexample)
	}
	m := corpusBytes.FindSubmatch(saved)
	if m == nil {
		t.Fatalf("saved file %q is not a corpus file for one []byte", saved)
	}
	in, err := strconv.Unquote(string(m[1]))
	if err != nil {
		t.Fatal(err)
	}
	if len(in) != 3 {
		t.Errorf("saved input %q; the uncommitted bug needs 3 bytes, so the minimized input has 3", in)
	}
	if out := reproduce(t, root, c); !strings.Contains(out, "too wide") {
		t.Errorf("the command failed for another reason:\n%s", out)
	}
	name := filepath.Base(c.File)
	if _, err := os.Stat(filepath.Join(root, "app/sys/testdata/fuzz/FuzzCrash", name)); err != nil {
		t.Errorf("the command did not put the input in the package's corpus: %v", err)
	}
}

var rareValue = regexp.MustCompile(`rare value (\d+)`)

func checkRareCrasher(t *testing.T, root, crashers string, c adapterproto.Crasher) {
	m := rareValue.FindStringSubmatch(c.Counterexample)
	if m == nil {
		t.Fatalf("counterexample %q does not hold what the property printed", c.Counterexample)
	}
	if v, err := strconv.ParseUint(m[1], 10, 64); err != nil || v%100003 != 99999 {
		t.Errorf("counterexample %s passes the property (%v)", m[1], err)
	}
	if !strings.Contains(c.Counterexample, "draw v: ") {
		t.Errorf("counterexample %q does not hold the drawn value", c.Counterexample)
	}
	if n, err := strconv.ParseUint(c.Seed, 10, 64); err != nil || n == 0 {
		t.Errorf("seed %q; rapid takes 0 as a request for a random seed (%v)", c.Seed, err)
	}
	if c.File != "" {
		saved := filepath.Join(crashers, filepath.FromSlash(c.File))
		if data, err := os.ReadFile(saved); err != nil || !strings.Contains(string(data), m[0]) {
			t.Errorf("saved fail file %q (%v) is not for %s", data, err, m[0])
		}
	} else if c.Note == "" {
		t.Error("no note says why nothing was saved")
	}
	if !c.Reproduced {
		t.Errorf("%s fails on every replay of its input, but is reported as not reproduced: %s", c.Target, c.Note)
	}
	if out := reproduce(t, root, c); !strings.Contains(out, m[0]) {
		t.Errorf("the command did not fail on the reported counterexample %s:\n%s", m[0], out)
	}
}

const recorderSrc = `package %s

import (
	"fmt"
	"os"
	"testing"

	. "pgregory.net/rapid"
)

func record(t *testing.T, s string) {
	file := os.Getenv("RECORD")
	if file == "" {
		return
	}
	f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintln(f, t.Name()+"="+s)
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}
`

const drawsSrc = `
func TestDraws(t *testing.T) {
	first := true
	Check(t, func(r *T) {
		v := Uint64Range(0, 1<<40).Draw(r, "v")
		if first {
			first = false
			record(t, fmt.Sprint(v))
		}
		if Rare(v) {
			r.Fatalf("rare value %d", v)
		}
	})
}
`

const redSrc = `
func TestRed(t *testing.T) {
	record(t, "ran")
	Check(t, func(r *T) { r.Fatalf("always red") })
}
`

const subTestSrc = `package sub

import "testing"

func FuzzSub(f *testing.F) {
	f.Add([]byte("a"))
	f.Fuzz(func(t *testing.T, b []byte) { Width(b) })
}
`

// recordedModule is a module at the git top-level, with one target in its root package, whose
// campaigns share a cache and a directory of crashers.
type recordedModule struct{ root, crashers, cache string }

func newRecordedModule(t *testing.T) recordedModule {
	t.Helper()
	mod, sum := rapidMod(t, "example.com/m", "")
	return recordedModule{crashers: t.TempDir(), cache: filepath.Join(t.TempDir(), "coverage"), root: campaignModule(t, map[string]string{
		"go.mod": mod, "go.sum": sum,
		"m.go":            "package m\n\nfunc Rare(v uint64) bool { return v%100003 == 99999 }\n",
		"m_test.go":       fmt.Sprintf(recorderSrc, "m") + drawsSrc,
		"red/red_test.go": fmt.Sprintf(recorderSrc, "red") + redSrc,
		"sub/sub.go":      "package sub\n\n" + widthBug,
		"sub/sub_test.go": subTestSrc,
	})}
}

type recordedCampaign struct {
	campaignResult
	draws  []string // the first value each TestDraws process drew
	redRan bool
}

func (m recordedModule) campaign(t *testing.T, cache string, budget time.Duration, seed uint64, paths ...string) recordedCampaign {
	t.Helper()
	crashers, err := filepath.Rel(m.root, m.crashers)
	if err != nil {
		t.Fatal(err)
	}
	var s adapterkit.Scope
	for _, p := range paths {
		s = append(s, adapterkit.ScopeEntry{Path: p})
	}
	rec := filepath.Join(t.TempDir(), "record")
	got := recordedCampaign{campaignResult: campaignCall{root: m.root, scope: writeScope(t, s), crashers: crashers, cache: cache,
		budget: budget, seed: seed, env: []string{"RECORD=" + rec}}.run(t)}
	wantTarget(t, got.campaignResult, "TestRed", "red/red_test.go", "failing")
	want := []string{"TestDraws", "TestRed"}
	if slices.Contains(paths, "sub/sub.go") {
		want = []string{"FuzzSub", "TestDraws", "TestRed"}
	}
	if !slices.Equal(got.names(), want) {
		t.Fatalf("scope %v: targets %v, want %v", paths, got.names(), want)
	}
	for _, l := range readLines(t, rec) {
		if v, ok := strings.CutPrefix(l, "TestDraws="); ok {
			got.draws = append(got.draws, v)
		} else {
			got.redRan = true
		}
	}
	return got
}

func (m recordedModule) savedCrashers(t *testing.T) map[string]string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(m.crashers, "*", "*"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		out[f] = string(data)
	}
	return out
}

// TestCampaignReusesCoverage runs several campaigns on one commit, as a user would.
func TestCampaignReusesCoverage(t *testing.T) {
	t.Parallel()
	const long = 30 * time.Second
	m := newRecordedModule(t)

	first := m.campaign(t, m.cache, long, 1, "m.go")
	if !first.redRan || len(first.draws) < 3 {
		t.Fatalf("draws %v, TestRed ran %v; the first campaign gathers coverage and then runs rounds", first.draws, first.redRan)
	}
	checkRareCrasher(t, m.root, m.crashers, first.crashers["TestDraws"])
	if c := first.crashers["TestDraws"].Reproduce; strings.Contains(c, " -C ") {
		t.Errorf("%s: the module is at the manifest root", c)
	}
	saved := m.savedCrashers(t)

	other := m.campaign(t, m.cache, long, 2, "m.go", "sub/sub.go")
	if c := other.crashers["FuzzSub"]; !c.Reproduced {
		t.Errorf("FuzzSub fails on every replay of its input, but is reported as not reproduced: %s", c.Note)
	}

	checkSeeds(t, first, other, m.campaign(t, m.cache, long, 1, "m.go"), m.campaign(t, "", long, 2, "m.go"))
	checkShortBudget(t, m.campaign(t, m.cache, 9*time.Second, 3, "m.go", "sub/sub.go"))
	now := m.savedCrashers(t)
	for file, data := range saved {
		if now[file] != data {
			t.Errorf("a later campaign changed the saved crasher %s", file)
		}
	}
	// Last, since it adds the failing input to the module.
	reproduce(t, m.root, other.crashers["FuzzSub"])
}

// checkSeeds takes a campaign that gathered coverage, two that reused it, with another seed and with
// the first one's, and one that had no cache.
func checkSeeds(t *testing.T, first, other, again, uncached recordedCampaign) {
	for _, c := range []recordedCampaign{other, again} {
		if c.redRan || len(c.draws) == 0 || c.draws[0] == first.draws[0] {
			t.Fatalf("draws %v, TestRed ran %v; a campaign with cached coverage gathers none", c.draws, c.redRan)
		}
	}
	if d := first.draws; d[0] == d[1] || d[1] == d[2] || d[0] == d[2] {
		t.Errorf("discovery and the first two rounds started with %v; each has a seed of its own", d[:3])
	}
	if again.draws[0] != first.draws[1] {
		t.Errorf("seed 1 started its first round with %s, then with %s; the campaign's seed fixes every run's", first.draws[1], again.draws[0])
	}
	if other.draws[0] == first.draws[1] {
		t.Errorf("seeds 1 and 2 both started with %s; a new campaign must try new inputs", other.draws[0])
	}
	if len(uncached.draws) == 0 || uncached.draws[0] != first.draws[0] {
		t.Errorf("discovery started with %s, and on the same commit with %v; its seed is fixed", first.draws[0], uncached.draws)
	}
}

func checkShortBudget(t *testing.T, got recordedCampaign) {
	ran := 0
	for _, name := range []string{"FuzzSub", "TestDraws"} {
		if x := got.targets[name]; x.Status == "ran" {
			ran++
		} else if x.Status != "not-run" || !strings.Contains(x.Reason, "budget") {
			t.Errorf("%+v; a target the budget cannot hold is not run, for that reason", x)
		}
	}
	if ran > 1 {
		t.Errorf("%d targets ran in 9 seconds, at 5 seconds each", ran)
	}
}

const hangSrc = `package hang

import (
	"os"
	"testing"
	"time"

	"example.com/m/quick"
	"pgregory.net/rapid"
)

func TestHang(t *testing.T) {
	quick.Quick()
	if err := os.WriteFile(os.Getenv("STARTED"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Hour)
	rapid.Check(t, func(t *rapid.T) {})
}
`

const quickTestSrc = `package quick

import (
	"os"
	"slices"
	"testing"
)

func FuzzQuick(f *testing.F) {
	f.Add([]byte("a"))
	f.Fuzz(func(t *testing.T, b []byte) {
		Quick()
		if slices.Contains(os.Args, "-test.fuzzworker") {
			if err := os.WriteFile(os.Getenv("STARTED"), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	})
}
`

func quickFiles(t *testing.T) map[string]string {
	t.Helper()
	mod, sum := rapidMod(t, "example.com/m", "")
	return map[string]string{"go.mod": mod, "go.sum": sum, "quick/quick.go": "package quick\n\nfunc Quick() {}\n", "quick/quick_test.go": quickTestSrc}
}

func TestCampaignBudgetSpentOnDiscovery(t *testing.T) {
	t.Parallel()
	files := quickFiles(t)
	files["hang/hang_test.go"] = hangSrc
	root := campaignModule(t, files)
	for _, budget := range []time.Duration{time.Millisecond, 4 * time.Second} {
		cache := filepath.Join(t.TempDir(), "coverage")
		got := campaignCall{root: root, scope: writeScope(t, adapterkit.Scope{{Path: "quick/quick.go"}}), cache: cache, budget: budget,
			env: []string{"STARTED=" + filepath.Join(t.TempDir(), "started")}}.run(t)
		if !slices.Equal(got.names(), []string{"FuzzQuick", "TestHang"}) {
			t.Fatalf("budget %s: targets %v; every target found is reported", budget, got.names())
		}
		for name, x := range got.targets {
			if x.Status != "not-run" || !strings.Contains(x.Reason, "budget") {
				t.Errorf("budget %s: %s is %s (%s); discovery used the whole budget", budget, name, x.Status, x.Reason)
			}
		}
		if files, err := os.ReadDir(cache); err == nil && len(files) > 0 {
			t.Errorf("budget %s: cached incomplete coverage %v", budget, files)
		}
	}
}

func TestCampaignWithoutGoIsEnvironment(t *testing.T) {
	t.Parallel()
	root := committedModule(t, map[string]string{"a/a.go": parseSrc, "a/a_test.go": fuzzTargetSrc})
	got := campaignCall{root: root, scope: writeScope(t, adapterkit.Scope{{Path: "a/a.go"}}), budget: time.Minute,
		env: []string{"PATH=" + t.TempDir()}}.run(t)
	if got.Environment == nil || !strings.Contains(got.Environment.Message, "go is not on PATH") {
		t.Fatalf("environment %+v; a missing toolchain is reported as such", got.Environment)
	}
}

func TestCampaignUsageErrorsRunNoTool(t *testing.T) {
	scope := writeScope(t, adapterkit.Scope{{Path: "a/a.go"}})
	dir := t.TempDir()
	marker := markingTools(t)
	valid := map[string]string{"scope": scope, "budget": "10s", "seed": "1", "out": filepath.Join(dir, "out"), "crashers": filepath.Join(dir, "crashers")}
	check := func(what string, flags map[string]string, extra ...string) {
		args := []string{"campaign"}
		for _, k := range slices.Sorted(maps.Keys(flags)) {
			args = append(args, "--"+k, flags[k])
		}
		var stdout, stderr bytes.Buffer
		if code := run(append(args, extra...), &stdout, &stderr); code != 2 || stdout.Len() > 0 || stderr.Len() == 0 {
			t.Errorf("%s: exit %d, stdout %q, stderr %q; a usage error exits 2 and says why", what, code, stdout.String(), stderr.String())
		}
	}
	for name := range valid {
		without := maps.Clone(valid)
		delete(without, name)
		check("without --"+name, without)
	}
	for _, bad := range [][2]string{{"budget", "0s"}, {"budget", "-1s"}, {"budget", "soon"}, {"seed", "-1"}, {"seed", "x"}, {"scope", filepath.Join(dir, "absent")}} {
		flags := maps.Clone(valid)
		flags[bad[0]] = bad[1]
		check("--"+bad[0]+" "+bad[1], flags)
	}
	check("extra argument", valid, "a/a.go")
	check("unknown flag", valid, "--changed-from=HEAD")
	if ran, err := os.ReadFile(marker); err == nil {
		t.Errorf("a rejected campaign ran tools:\n%s", ran)
	}
	if left, err := os.ReadDir(dir); err != nil || len(left) > 0 {
		t.Errorf("a rejected campaign created %v (%v)", left, err)
	}
}

func TestDescribeAdvertisesCampaign(t *testing.T) {
	if v, _ := invoke(t, "describe"); v["campaign"] != true {
		t.Fatalf("campaign = %v; without it, assure fuzz reports that this adapter does not support campaigns", v["campaign"])
	}
}

// A package that cannot be measured has its own targets reported as not run. It must not keep the
// targets of other packages from running.
func TestCampaignSurvivesAPackageItCannotMeasure(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ src, reason, detail string }{
		"test file with a syntax error": {
			"package bad\n\nimport \"testing\"\n\nfunc FuzzBad(f *testing.F) { ( }\n",
			"its test binary does not build", "bad_test.go:5:",
		},
		"TestMain that exits 0 by itself": {
			"package bad\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) { os.Exit(0) }\n\nfunc FuzzBad(f *testing.F) { f.Fuzz(func(t *testing.T, b []byte) {}) }\n",
			"which lines it runs could not be measured", "exited 0 without",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := campaignModule(t, map[string]string{
				"bad/bad_test.go": c.src, "sub/sub.go": "package sub\n\n" + widthBug, "sub/sub_test.go": subTestSrc,
			})
			cache := filepath.Join(t.TempDir(), "coverage")
			got := campaignCall{root: root, scope: writeScope(t, adapterkit.Scope{{Path: "sub/sub.go"}}), cache: cache, budget: 30 * time.Second}.run(t)
			wantTarget(t, got, "FuzzSub", "sub/sub_test.go", "ran")
			if x := wantTarget(t, got, "FuzzBad", "bad/bad_test.go", "not-run"); !strings.HasPrefix(x.Reason, c.reason) || !strings.Contains(x.Reason, c.detail) {
				t.Errorf("reason %q; want one that starts with %q and mentions %q", x.Reason, c.reason, c.detail)
			}
			if files, err := os.ReadDir(cache); err == nil && len(files) > 0 {
				t.Errorf("cached %v although FuzzBad's coverage is unknown", files)
			}
		})
	}
}
