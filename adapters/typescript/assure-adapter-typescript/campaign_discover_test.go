package main

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/hello-world-bfree/assure/internal/adapterkit"
	"github.com/hello-world-bfree/assure/internal/adapterproto"
)

// innermost is the documented choice for one file, given its outcome in each unit from the outermost
// in: the innermost unit that could run the file decides, and one that could not decides only when no
// unit could. It is -1 when no unit lists the file.
func innermost(outcomes []string) int {
	last := -1
	for i, o := range slices.Backward(outcomes) {
		if o == "ready" || o == "failing" {
			return i
		}
		if o == "not-run" && last < 0 {
			last = i
		}
	}
	return last
}

func unitLabel(i int) string { return fmt.Sprintf("unit %d", i) }

// merged runs mergeUnits on the outcomes of each file, and returns "<status> in <unit>" for each.
func merged(t fataler, files map[string][]string, depth int) map[string]string {
	units := make([]unitTargets, depth)
	for i := range units {
		u := &campaignUnit{orig: unitLabel(i)}
		for _, p := range slices.Sorted(maps.Keys(files)) {
			switch o := files[p][i]; o {
			case "":
			case "ready":
				units[i].ready = append(units[i].ready, tsTarget{u: u, path: p})
			default:
				units[i].settled = append(units[i].settled, adapterproto.CampaignTarget{Path: p, Status: o, Reason: u.orig})
			}
		}
	}
	ready, settled := mergeUnits(units)
	got := map[string]string{}
	add := func(path, outcome string) {
		if old, dup := got[path]; dup {
			t.Fatalf("%s is reported as %s and as %s", path, old, outcome)
		}
		got[path] = outcome
	}
	for _, r := range ready {
		add(r.path, "ready in "+r.u.orig)
	}
	for _, s := range settled {
		add(s.Path, s.Status+" in "+s.Reason)
	}
	return got
}

func TestMergeUnitsPrefersTheInnermostUnitThatRunsTheFile(t *testing.T) {
	outcome := rapid.SampledFrom([]string{"", "ready", "failing", "not-run"})
	rapid.Check(t, func(t *rapid.T) {
		depth := rapid.IntRange(1, 4).Draw(t, "depth")
		files, want := map[string][]string{}, map[string]string{}
		for _, p := range []string{"p/a.test.ts", "p/q/a.test.ts", "p/q/b.test.ts"} {
			outcomes := rapid.SliceOfN(outcome, depth, depth).Draw(t, p)
			i := innermost(outcomes)
			files[p] = outcomes
			if i >= 0 {
				want[p] = outcomes[i] + " in " + unitLabel(i)
			}
		}
		if got := merged(t, files, depth); !maps.Equal(got, want) {
			t.Fatalf("outcomes from the outer unit in %v\nmerge to %v\nwant %v", files, got, want)
		}
	})
}

func TestMergeUnitsReportsTheFailureOfTheOnlyUnitThatRunsTheFile(t *testing.T) {
	for _, outcomes := range [][]string{{"failing", "not-run"}, {"ready", "failing", "not-run"}} {
		i := innermost(outcomes)
		want := outcomes[i] + " in " + unitLabel(i)
		if got := merged(t, map[string][]string{"p/a.test.ts": outcomes}, len(outcomes))["p/a.test.ts"]; got != want {
			t.Errorf("outcomes from the outer unit in %q merge to %q, want %q; the inner unit's result wins unless only the outer unit can run the file", outcomes, got, want)
		}
	}
}

// stubScript is a vitest that copies prepared answers to the files its flags name. An answer that was
// not prepared is not written.
const stubScript = `#!/bin/sh
answers='%s'
for file; do :; done
name=${file##*/}
give() { if [ -f "$answers/$1" ]; then cp "$answers/$1" "$2"; fi; }
for a; do
  case $a in
    --json=*) give list.json "${a#*=}" ;;
    --outputFile=*) give "$name.report" "${a#*=}" ;;
    --coverage.reportsDirectory=*) mkdir -p "${a#*=}"; give "$name.coverage" "${a#*=}/coverage-final.json" ;;
  esac
done
if [ -n "$ASSURE_CAMPAIGN_ERRORS" ]; then give "$name.errors" "$ASSURE_CAMPAIGN_ERRORS"; fi
if [ -f "$answers/$name.exit" ]; then echo "stub says no"; exit "$(cat "$answers/$name.exit")"; fi
`

type stubUnit struct {
	*campaignUnit
	answers string
}

// newStubUnit is a unit at the manifest root whose copy is already made.
func newStubUnit(t *testing.T) stubUnit {
	t.Helper()
	dir := realTempDir(t)
	at := func(name string) string { return filepath.Join(dir, name) }
	for _, d := range []string{"tree", "answers", "orig"} {
		if err := os.Mkdir(at(d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	exe(t, at("vitest"), fmt.Sprintf(stubScript, at("answers")))
	return stubUnit{answers: at("answers"), campaignUnit: &campaignUnit{
		c:    runContext{root: at("orig"), top: at("orig"), tools: map[string]map[string]resolved{at("orig"): {"vitest": {bin: at("vitest")}}}},
		orig: at("orig"), dir: dir, root: at("tree"), tree: at("tree"), unit: at("tree"), seed: "1", coverage: true,
	}}
}

func (s stubUnit) in(rel string) string { return filepath.Join(s.root, filepath.FromSlash(rel)) }

func (s stubUnit) answer(t fataler, name string, v any) {
	if err := writeJSON(filepath.Join(s.answers, name), v); err != nil {
		t.Fatalf("%v", err)
	}
}

func (s stubUnit) lists(t fataler, files ...string) {
	listed := []map[string]string{}
	for _, f := range files {
		listed = append(listed, map[string]string{"file": s.in(f)})
	}
	s.answer(t, "list.json", listed)
}

const propertySource = "import fc from \"fast-check\";\n"

// adds puts a property test into the copy, with one test of the given status, and the lines each file
// runs in functions. Without lines, vitest writes no coverage.
func (s stubUnit) adds(t *testing.T, file, status string, lines map[string][]int) {
	t.Helper()
	writeTree(t, s.root, map[string]string{file: propertySource})
	result := vitestFile{Name: s.in(file), Status: "passed", AssertionResults: []vitestAssertion{asserted(status, "holds")}}
	if status == "failed" {
		result.Status = "failed"
	}
	s.answer(t, filepath.Base(file)+".report", vitestReport{TestResults: []vitestFile{result}})
	if lines == nil {
		return
	}
	report := map[string]istanbulFile{}
	for name, ran := range lines {
		f := istanbulFile{
			// Every module has a statement of its own, which runs when the file is imported.
			StatementMap: map[string]istanbulRange{"0": span(9, 9)}, S: map[string]int{"0": 1},
			FnMap: map[string]istanbulFunc{}, F: map[string]int{},
		}
		for i, l := range ran {
			id := fmt.Sprint(i + 1)
			f.StatementMap[id], f.S[id] = span(l, l), 1
			f.FnMap[id], f.F[id] = istanbulFunc{Decl: span(l, l), Loc: span(l, l)}, 1
		}
		report[s.in(name)] = f
	}
	s.answer(t, filepath.Base(file)+".coverage", report)
}

// outcomes is what discovery decided for each file.
func (s stubUnit) outcomes(t *testing.T, ca adapterkit.CampaignArgs) (map[string]string, []adapterproto.CampaignTarget) {
	t.Helper()
	ready, settled, err := s.discover(t.Context(), ca, []string{"src/a.ts"})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, r := range ready {
		got[r.path] = "ready"
	}
	for _, x := range settled {
		got[x.Path] = x.Status
	}
	return got, settled
}

func TestDiscoverySelectsTheFilesThatReachTheScope(t *testing.T) {
	const file = "tests/a.test.ts"
	scope := adapterkit.Scope{{Path: "src/a.ts", Ranges: [][2]int{{2, 2}}}, {Path: file}}
	for name, c := range map[string]struct {
		status string
		lines  map[string][]int
		want   string
	}{
		"passes in the scope":                 {"passed", map[string][]int{"src/a.ts": {2}}, "ready"},
		"passes beside the scope":             {"passed", map[string][]int{"src/a.ts": {3}}, ""},
		"passes and only imports":             {"passed", map[string][]int{"src/a.ts": {}}, ""},
		"passes and runs no source":           {"passed", map[string][]int{}, ""},
		"runs only its own lines":             {"passed", map[string][]int{file: {2}}, ""},
		"fails in the scope":                  {"failed", map[string][]int{"src/a.ts": {2}}, "failing"},
		"fails beside the scope":              {"failed", map[string][]int{"src/a.ts": {3}}, ""},
		"fails before its coverage is stored": {"failed", nil, "failing"},
		"passes without coverage":             {"passed", nil, "not-run"},
		"is skipped":                          {"skipped", map[string][]int{}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			s := newStubUnit(t)
			s.lists(t, file)
			s.adds(t, file, c.status, c.lines)
			if got, settled := s.outcomes(t, adapterkit.CampaignArgs{Scope: scope}); got[file] != c.want {
				t.Errorf("%q, want %q; %+v", got[file], c.want, settled)
			}
		})
	}
}

// Its coverage was read, so its lines are known: none is in the scope.
func TestDiscoveryLeavesOutAFailingFileThatRunsNoSource(t *testing.T) {
	const file = "tests/a.test.ts"
	for name, lines := range map[string]map[string][]int{
		"no source file loaded": {}, "source only imported": {"src/a.ts": {}}, "only its own lines": {file: {2}},
	} {
		t.Run(name, func(t *testing.T) {
			s := newStubUnit(t)
			s.lists(t, file)
			s.adds(t, file, "failed", lines)
			if got, settled := s.outcomes(t, adapterkit.CampaignArgs{Scope: adapterkit.Scope{{Path: "src/a.ts"}}}); len(got) > 0 {
				t.Errorf("%+v; a target is selected when its lines intersect the scope", settled)
			}
		})
	}
}

func TestDiscoveryDoesNotTakeUnreadableCoverageForNone(t *testing.T) {
	for name, spoil := range map[string]func(*testing.T, stubUnit){
		"not JSON": func(t *testing.T, s stubUnit) {
			writeTree(t, s.answers, map[string]string{"a.test.ts.coverage": "{"})
		},
		"a source file that cannot be classified": func(t *testing.T, s stubUnit) {
			if os.Geteuid() == 0 {
				t.Skip("root can read every file")
			}
			t.Chdir(s.root)
			exe(t, s.in("src/a.ts"), "")
			if err := os.Chmod(s.in("src/a.ts"), 0); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, cache := newStubUnit(t), t.TempDir()
			s.lists(t, "tests/a.test.ts")
			s.adds(t, "tests/a.test.ts", "passed", map[string][]int{"src/a.ts": {2}})
			spoil(t, s)
			got, settled := s.outcomes(t, adapterkit.CampaignArgs{Scope: scopedA, CoverageCache: cache})
			if got["tests/a.test.ts"] != "not-run" || !strings.Contains(settled[0].Reason, "coverage") {
				t.Errorf("%+v; whether the file reaches the scope is unknown, and the reason says why", settled)
			}
			wantNoFiles(t, cache, "discovery was incomplete")
		})
	}
}

func TestDiscoveryDoesNotGiveAFileTheLinesOfAnother(t *testing.T) {
	inScope := map[string][]int{"src/a.ts": {2}}
	t.Run("of the file before it", func(t *testing.T) {
		s := newStubUnit(t)
		s.lists(t, "tests/a.test.ts", "tests/b.test.ts")
		s.adds(t, "tests/a.test.ts", "passed", inScope)
		s.adds(t, "tests/b.test.ts", "passed", nil)
		got, _ := s.outcomes(t, adapterkit.CampaignArgs{Scope: scopedA})
		if want := map[string]string{"tests/a.test.ts": "ready", "tests/b.test.ts": "not-run"}; !maps.Equal(got, want) {
			t.Errorf("%v, want %v", got, want)
		}
	})
	t.Run("that cannot be deleted", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root can delete from a read-only directory")
		}
		s := newStubUnit(t)
		s.lists(t, "tests/b.test.ts")
		s.adds(t, "tests/a.test.ts", "passed", inScope)
		s.adds(t, "tests/b.test.ts", "passed", nil)
		reports := filepath.Join(s.dir, "coverage")
		writeTree(t, reports, map[string]string{"coverage-final.json": readFile(t, filepath.Join(s.answers, "a.test.ts.coverage"))})
		if err := os.Chmod(reports, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.Chmod(reports, 0o755); err != nil {
				t.Error(err)
			}
		})
		if got, _ := s.outcomes(t, adapterkit.CampaignArgs{Scope: scopedA}); got["tests/b.test.ts"] != "not-run" {
			t.Errorf("%v; tests/b.test.ts wrote no coverage", got)
		}
	})
}

func TestDiscoveryKeepsEachUnitsCoverageApart(t *testing.T) {
	cache := t.TempDir()
	for _, unit := range []string{"p", "q"} {
		file := unit + "/tests/a.test.ts"
		for _, again := range []bool{false, true} {
			s := newStubUnit(t)
			s.orig = filepath.Join(s.c.root, unit)
			s.c.tools[s.orig] = s.c.tools[s.c.root]
			if !again {
				s.lists(t, file)
				s.adds(t, file, "passed", map[string][]int{"src/a.ts": {2}})
			}
			got, _ := s.outcomes(t, adapterkit.CampaignArgs{Scope: scopedA, CoverageCache: cache})
			if want := map[string]string{file: "ready"}; !maps.Equal(got, want) {
				t.Errorf("unit %s, cached %v: %v, want %v", unit, again, got, want)
			}
		}
	}
}

// vitest names a file once for each project that runs it, in an order that can change.
func TestPropertyFilesListsEachFileOnceInOneOrder(t *testing.T) {
	s := newStubUnit(t)
	writeTree(t, s.root, map[string]string{
		"tests/a.test.ts": propertySource, "tests/b.test.ts": propertySource, "tests/plain.test.ts": "import { test } from \"vitest\";\n",
		"tests/shared.ts": propertySource,
	})
	writeTree(t, s.dir, map[string]string{"above.test.ts": propertySource})
	for link, to := range map[string]string{"tests/toa.test.ts": "a.test.ts", "tests/toshared.test.ts": "shared.ts"} {
		if err := os.Symlink(to, s.in(link)); err != nil {
			t.Fatal(err)
		}
	}
	all := []string{"tests/a.test.ts", "tests/b.test.ts", "tests/plain.test.ts", "tests/toa.test.ts", "tests/toshared.test.ts", "../above.test.ts"}
	rapid.Check(t, func(t *rapid.T) {
		listed := rapid.SliceOfN(rapid.SampledFrom(all), 0, 10).Draw(t, "listed")
		s.lists(t, listed...)
		var want []string
		for _, f := range []string{"tests/a.test.ts", "tests/b.test.ts", "tests/toa.test.ts", "tests/toshared.test.ts"} {
			// toa runs the tests of a, which only counts as a repeat when vitest lists a as well.
			if slices.Contains(listed, f) && (f != "tests/toa.test.ts" || !slices.Contains(listed, "tests/a.test.ts")) {
				want = append(want, f)
			}
		}
		got, err := s.propertyFiles(context.Background())
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("listed %v: %v (%v), want %v", listed, got, err, want)
		}
	})
}

// Without an error, a unit whose test files are unknown would look like one that has none, and its empty
// coverage would be cached.
func TestDiscoveryFailsWhenTheTestFilesAreUnknown(t *testing.T) {
	for name, c := range map[string]struct {
		spoil func(*testing.T, stubUnit)
		says  string
	}{
		"vitest fails after it wrote a list": {func(t *testing.T, s stubUnit) { writeTree(t, s.answers, map[string]string{"list.json.exit": "4"}) }, "stub says no"},
		"vitest writes no list": {func(t *testing.T, s stubUnit) {
			if err := os.Rename(filepath.Join(s.answers, "list.json"), filepath.Join(s.answers, "unused")); err != nil {
				t.Fatal(err)
			}
		}, "listing test files: vitest exited 0"},
		"the list is not JSON":  {func(t *testing.T, s stubUnit) { writeTree(t, s.answers, map[string]string{"list.json": "[{"}) }, "listing test files"},
		"a listed file is gone": {func(t *testing.T, s stubUnit) { s.lists(t, "tests/a.test.ts", "tests/gone.test.ts") }, "gone.test.ts"},
		"vitest does not start": {func(t *testing.T, s stubUnit) {
			s.c.tools[s.orig]["vitest"] = resolved{bin: filepath.Join(s.dir, "absent")}
		}, "absent"},
	} {
		t.Run(name, func(t *testing.T) {
			s, cache := newStubUnit(t), t.TempDir()
			s.lists(t, "tests/a.test.ts")
			s.adds(t, "tests/a.test.ts", "passed", map[string][]int{"src/a.ts": {2}})
			c.spoil(t, s)
			ready, settled, err := s.discover(t.Context(), adapterkit.CampaignArgs{Scope: scopedA, CoverageCache: cache}, nil)
			if err == nil || !strings.Contains(err.Error(), c.says) {
				t.Errorf("targets %v and %+v, error %v; want one that mentions %q", ready, settled, err, c.says)
			}
			wantNoFiles(t, cache, "the test files are unknown")
		})
	}
}

func TestDiscoverySaysWhyVitestDidNotStart(t *testing.T) {
	s := newStubUnit(t)
	s.c.tools[s.orig]["vitest"] = resolved{bin: filepath.Join(s.dir, "absent")}
	_, settled, err := s.firstRuns(t.Context(), "coverage", []string{"tests/a.test.ts"})
	if err != nil || len(settled) != 1 || settled[0].Status != "not-run" || !strings.Contains(settled[0].Reason, "absent") {
		t.Errorf("%+v, error %v; the reason names the program that is missing", settled, err)
	}
}

func TestDiscoveryThatNeverListedAUnit(t *testing.T) {
	ended, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	for unit, file := range map[string]string{".": "package.json", "packages/p": "packages/p/package.json", "..": ""} {
		s := newStubUnit(t)
		s.orig = filepath.Join(s.c.root, filepath.FromSlash(unit))
		s.c.tools[s.orig] = s.c.tools[s.c.root]
		ready, settled, err := s.discover(ended, adapterkit.CampaignArgs{Scope: scopedA}, nil)
		if len(ready) > 0 {
			t.Errorf("unit %s: ready %v after the budget ended", unit, ready)
		}
		if file == "" {
			// A unit above the manifest root has no path to report.
			if err == nil || !strings.Contains(err.Error(), "budget ended") {
				t.Errorf("unit %s: targets %+v, error %v; the unit was not measured", unit, settled, err)
			}
			continue
		}
		if err != nil || len(settled) != 1 || settled[0].Path != file || settled[0].Status != "not-run" || settled[0].FoundBy != "coverage" || !strings.Contains(settled[0].Reason, "budget ended") {
			t.Errorf("unit %s: %+v, error %v; want %s, not run because the budget ended", unit, settled, err, file)
		}
	}
}

// a.ts and a.tsx share their fuzz files.
func TestPairByNameNamesEachFileOnce(t *testing.T) {
	s := newStubUnit(t)
	files := map[string]string{"src/a.fuzz.test.ts": "", "src/a.fuzz.test.tsx": ""}
	writeTree(t, s.c.root, files)
	writeTree(t, s.root, files)
	if got, want := s.pairByName([]string{"src/a.ts", "src/a.tsx"}), []string{"src/a.fuzz.test.ts", "src/a.fuzz.test.tsx"}; !slices.Equal(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
}

// A soft assertion, or a second hook, puts other messages before fast-check's.
func TestVerdictKeepsACounterexampleThatIsNotTheFirstMessage(t *testing.T) {
	const other, property = "Error: soft", "Error: Property failed after 1 tests\n{ seed: 4, path: \"0\" }\nCounterexample: [1]\nShrunk 0 time(s)"
	result := func(status string, tests ...vitestAssertion) vitestFile {
		return vitestFile{Name: copyRoot + "/a.test.ts", Status: status, AssertionResults: tests}
	}
	test, hooks, unhandled := finished(1, result("failed", asserted("failed", "p", other, property))), finished(1, result("failed", asserted("passed", "p"))), finished(1, result("passed", asserted("passed", "p")))
	hooks.errors.Hooks = []string{other, property}
	unhandled.errors.Unhandled = []string{other, property}
	for name, run := range map[string]vitestRun{"test": test, "hooks": hooks, "unhandled": unhandled} {
		if failed, err := parsedTarget("a.test.ts").verdict(run); err != nil || failed == nil || !strings.Contains(failed.text, "Counterexample: [1]") {
			t.Errorf("%s: failure %+v, error %v; want the counterexample", name, failed, err)
		}
	}
}

func TestVerdictNamesTheOnlyTestOfADeadWorker(t *testing.T) {
	run := finished(1, vitestFile{Name: copyRoot + "/a.test.ts", Status: "passed", AssertionResults: []vitestAssertion{asserted("pending", "busy")}})
	run.errors.Unhandled = []string{"Error: worker exited"}
	if failed, err := parsedTarget("a.test.ts").verdict(run); err != nil || failed == nil || failed.test != "suite > busy" {
		t.Errorf("failure %+v, error %v; the test that was running is named", failed, err)
	}
}

// The project's provider is not installed, and its reporters write no file the adapter reads.
func TestCampaignReplacesTheProjectsCoverageTool(t *testing.T) {
	t.Parallel()
	f := realUnits(t, []string{""}, tsUnit("", withSetup+` coverage: { provider: "istanbul", reporter: ["text"] } `, map[string]string{
		"tests/a.test.ts": tsImports + "test(\"a\", () => fc.assert(fc.property(numbers, (n) => !rare(n) && nth(\"a\") === 1)));\n",
	}))
	got := campaignCall{campaignFixture: f, scope: scopedRare, budget: 30 * time.Second, seed: 7}.run(t)
	got.wantTargets(t, map[string]string{"tests/a.test.ts": "ran"})
}

// vitest's static listing of tests rejects a file whose tests it cannot see.
func TestCampaignFindsTestsThatAHelperDefines(t *testing.T) {
	t.Parallel()
	f := realUnits(t, []string{""}, tsUnit("", withSetup, map[string]string{
		"tests/a.test.ts": tsImports + "const define = (add: typeof test) => add(\"a\", () => fc.assert(fc.property(numbers, (n) => !rare(n) && nth(\"a\") === 1)));\ndefine(test);\n",
	}))
	got := campaignCall{campaignFixture: f, scope: scopedRare, budget: 30 * time.Second, seed: 7}.run(t)
	got.wantTargets(t, map[string]string{"tests/a.test.ts": "ran"})
}

// reportsUnhandled gives a file's run an error that belongs to no test, and an exit code.
func (s stubUnit) reportsUnhandled(t *testing.T, file, code string) {
	t.Helper()
	s.answer(t, filepath.Base(file)+".errors", campaignErrors{Hooks: []string{}, Unhandled: []string{"Error: worker exited"}})
	writeTree(t, s.answers, map[string]string{filepath.Base(file) + ".exit": code})
}

func TestDiscoveryReportsADeadWorkerWhateverItsCoverageHolds(t *testing.T) {
	const file = "tests/a.test.ts"
	for name, lines := range map[string]map[string][]int{
		"no report": nil, "an empty report": {}, "a report of imports only": {"src/a.ts": {}},
	} {
		t.Run(name, func(t *testing.T) {
			ca := adapterkit.CampaignArgs{Scope: scopedA, CoverageCache: t.TempDir()}
			first := newStubUnit(t)
			first.lists(t, file)
			first.adds(t, file, "pending", lines)
			first.reportsUnhandled(t, file, "1")
			_, gathered := first.outcomes(t, ca)
			// This one has no answers, so only the cache can name the file.
			_, cached := newStubUnit(t).outcomes(t, ca)
			for from, settled := range map[string][]adapterproto.CampaignTarget{"gathered": gathered, "cached": cached} {
				if len(settled) != 1 || settled[0].Path != file || settled[0].Status != "failing" || !strings.Contains(settled[0].Reason, "worker exited") {
					t.Errorf("%s: %+v; whether the file reaches the scope is unknown, so it is reported as failing", from, settled)
				}
			}
		})
	}
}

func TestDiscoveryJudgesAFileWithAnUnhandledErrorByItsKnownLines(t *testing.T) {
	const file = "tests/a.test.ts"
	for name, c := range map[string]struct {
		code  string
		lines map[string][]int
		want  string
	}{
		"fails in the scope":     {"1", map[string][]int{"src/a.ts": {2}}, "failing"},
		"fails beside the scope": {"1", map[string][]int{"src/a.ts": {3}}, ""},
		"passes in the scope":    {"0", map[string][]int{"src/a.ts": {2}}, "ready"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newStubUnit(t)
			s.lists(t, file)
			s.adds(t, file, "passed", c.lines)
			s.reportsUnhandled(t, file, c.code)
			if got, settled := s.outcomes(t, adapterkit.CampaignArgs{Scope: scopedA}); got[file] != c.want {
				t.Errorf("%q, want %q; %+v", got[file], c.want, settled)
			}
		})
	}
}

func TestCampaignReportsARealWorkerThatDiesInDiscovery(t *testing.T) {
	t.Parallel()
	f := realUnits(t, []string{""}, tsUnit("", withSetup, map[string]string{
		"tests/dies.test.ts":  tsImports + "test(\"dies\", () => { rare(1); process.kill(process.pid, \"SIGKILL\"); });\n",
		"tests/alone.test.ts": tsImports + "test(\"alone\", () => fc.assert(fc.property(numbers, () => false)));\n",
	}))
	cache := filepath.Join(t.TempDir(), "coverage")
	for _, from := range []string{"gathered", "cached"} {
		got := campaignCall{campaignFixture: f, scope: scopedRare, cache: cache, budget: 30 * time.Second, seed: 7}.run(t)
		t.Log(from)
		got.wantTargets(t, map[string]string{"tests/dies.test.ts": "failing"})
	}
	if len(savedFiles(t, cache)) != 1 {
		t.Error("nothing was cached, so the second campaign shows nothing")
	}
}

// A config can let a run with an unhandled error pass. Its coverage was read, so its lines are known.
func TestDiscoveryLeavesOutAPassingFileWithAnIgnoredError(t *testing.T) {
	const file = "tests/a.test.ts"
	s := newStubUnit(t)
	s.lists(t, file)
	s.adds(t, file, "passed", map[string][]int{})
	s.reportsUnhandled(t, file, "0")
	if got, _ := s.outcomes(t, adapterkit.CampaignArgs{Scope: scopedA}); len(got) > 0 {
		t.Errorf("%v; a target is selected when its lines intersect the scope", got)
	}
}

// Without its coverage package vitest exits 1 unless coverage is off, even when only the project's own
// config turns it on. A real install in a test cannot show this: the linked vitest finds the package
// beside itself.
func TestDiscoveryWithoutTheCoverageToolTurnsCoverageOff(t *testing.T) {
	s := newStubUnit(t)
	s.coverage = false
	files := map[string]string{"src/a.fuzz.test.ts": propertySource}
	writeTree(t, s.c.root, files)
	s.adds(t, "src/a.fuzz.test.ts", "passed", nil)
	bare := filepath.Join(s.dir, "without-coverage")
	exe(t, bare, "#!/bin/sh\ncase \" $* \" in *' --coverage.enabled=false '*) exec '"+s.bin()+"' \"$@\" ;; esac\necho 'MISSING DEPENDENCY'\nexit 1\n")
	s.c.tools[s.orig]["vitest"] = resolved{bin: bare}
	got, settled := s.outcomes(t, adapterkit.CampaignArgs{Scope: scopedA})
	if want := map[string]string{"src/a.fuzz.test.ts": "ready"}; !maps.Equal(got, want) {
		t.Errorf("%v, want %v; %+v", got, want, settled)
	}
}
