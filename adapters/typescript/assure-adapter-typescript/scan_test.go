package main

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/hello-world-bfree/assure/internal/adapterkit"
	"github.com/hello-world-bfree/assure/internal/adapterproto"
	ev "github.com/hello-world-bfree/assure/internal/evidence"
)

func TestDescribeAdvertisesSensitivity(t *testing.T) {
	if v, _ := invoke(t, "describe"); v["sensitivity"] != true {
		t.Fatalf("sensitivity = %v; without it, assure does not read this adapter's sensitivity targets", v["sensitivity"])
	}
}

func TestFailOnBaseJudgesOnlyTheRegressionTest(t *testing.T) {
	r := newRepo(t, map[string]string{"src/old.sensitivity.mts": "base"}, nil)
	failOnBaseFake(t, r.top, r.data, r.top, ".")
	writeTree(t, r.top, map[string]string{
		"src/parse.ts": "export const parse = Number;\n", "src/old.sensitivity.mts": "head",
		"src/range.test.ts": "new", "src/cap.sensitivity.ts": "new", "checks/cap.sensitivity.tsx": "new", "checks/cap.sensitivity.cts": "new",
	})
	writeTree(t, r.data, map[string]string{
		"list.head.json": listing(t, listedTest{File: "src/range.test.ts", Name: "ends", Location: taskLocation{3, 1}}),
		"list.base.json": "[]",
		"run.base.json": `{"testResults": [{"name": "@ROOT@/src/range.test.ts", "status": "failed", "message": "", "assertionResults": [
  {"ancestorTitles": [], "title": "ends", "status": "failed", "failureMessages": ["off by one"], "location": {"line": 3, "column": 1}}]}]}`,
		"run.base.code": "1",
	})
	out := t.TempDir()
	j := failOnBaseIn(t, out, runIn(t, "VER-FAIL-ON-BASE", out))
	if got, want := outcomes(j), map[string]ev.Outcome{"src/range.test.ts.ends": ev.Failed}; !maps.Equal(got, want) {
		t.Errorf("cases %v, want %v", got, want)
	}
	for _, name := range []string{"list.head", "run.base"} {
		c := callOf(t, r.data, name)
		if want := []string{filepath.Join(c.cwd, "src", "range.test.ts")}; !slices.Equal(c.files(), want) {
			t.Errorf("%s was given %q, want %q; a declaration is not a test to select", name, c.files(), want)
		}
	}
	snap := filepath.Join(r.data, "snap")
	if text, _ := fileText(t, filepath.Join(snap, "src", "old.sensitivity.mts")); text != "base" {
		t.Errorf("on the base commit the declaration reads %q, want its content there", text)
	}
	if text, ok := fileText(t, filepath.Join(snap, "src", "cap.sensitivity.ts")); ok {
		t.Errorf("the new declaration, %q, is in the base tree", text)
	}
}

// Each tool here would leave a record, as the source file at the end shows.
func TestObjectivesNeedNothingOfADeclaration(t *testing.T) {
	r := newStrykerRepo(t)
	for _, name := range []string{"@vitest/coverage-v8", "fast-check"} {
		installTool(t, r.unit, name, toolNamed(t, name).lo)
	}
	// The fake vitest records its calls there.
	if err := os.MkdirAll(r.unitData, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTree(t, r.top, map[string]string{"packages/a/src/x.sensitivity.ts": "export const points = {};\n"})
	for _, obj := range []string{"VER-MUTATION-CHANGED", "VER-COVERAGE-RESOLUTION", "VER-ROBUST-FUZZ", "VER-FAIL-ON-BASE"} {
		if resp := runIn(t, obj, t.TempDir()); resp.Environment != nil {
			t.Fatalf("%s: %s", obj, resp.Environment.Message)
		}
		if ran := ranTools(t, r); len(ran) > 0 {
			t.Errorf("%s ran %v, though only a declaration changed", obj, ran)
		}
	}
	r.changeSource(t)
	if _, _, stderr := runRaw("VER-COVERAGE-RESOLUTION", t.TempDir()); !slices.Contains(ranTools(t, r), "vitest") {
		t.Errorf("a changed source file ran no vitest either, so the checks above show nothing: %s", stderr)
	}
}

// Vitest lists the test files of a nested package too.
func TestDeclarationsAreThoseUnderTheUnit(t *testing.T) {
	s := newStubUnit(t)
	s.root = s.in("sub")
	writeTree(t, s.tree, map[string]string{
		"package.json":                                  "{}",
		"above.sensitivity.ts":                          "",
		"sub/a.sensitivity.ts":                          "",
		"sub/src/b.sensitivity.tsx":                     "",
		"sub/checks/[id]/c d.sensitivity.mts":           "",
		"sub/checks/.hidden/e.sensitivity.cts":          "",
		"sub/checks/sensitivity.ts":                     "",
		"sub/checks/fsensitivity.ts":                    "",
		"sub/checks/g.sensitivity.js":                   "",
		"sub/checks/h.sensitivity.d.ts":                 "",
		"sub/checks/i.sensitivity.test.ts":              "",
		"sub/node_modules/j/j.sensitivity.ts":           "",
		"sub/packages/p/package.json":                   "{}",
		"sub/packages/p/src/nested/k.sensitivity.ts":    "",
		"sub/checks/l.sensitivity.ts/m.sensitivity.tsx": "",
	})
	got, err := s.declarations()
	slices.Sort(got)
	want := []string{"a.sensitivity.ts", "checks/.hidden/e.sensitivity.cts", "checks/[id]/c d.sensitivity.mts", "checks/l.sensitivity.ts/m.sensitivity.tsx", "packages/p/src/nested/k.sensitivity.ts", "src/b.sensitivity.tsx"}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("%q (%v), want %q", got, err, want)
	}
}

func TestScansWithoutABudgetAreNotRun(t *testing.T) {
	s := newStubUnit(t)
	ended, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	covered, settled := s.firstScans(ended, "coverage", []string{"src/a.sensitivity.ts"})
	want := adapterproto.CampaignTarget{Name: "a.sensitivity.ts", Path: "src/a.sensitivity.ts", FoundBy: "coverage", Kind: "sensitivity", Status: "not-run", Reason: lateDiscovery}
	if len(covered) > 0 || len(settled) != 1 || settled[0] != want {
		t.Errorf("covered %+v, settled %+v, want %+v", covered, settled, want)
	}
}

func (r campaignResult) measured(path string) []adapterproto.Measurement {
	var out []adapterproto.Measurement
	for _, m := range r.Measurements {
		if m.Path == path {
			out = append(out, m)
		}
	}
	return out
}

// fakeSteps are the measurements of the first n steps of a fake declaration without errors.
func fakeSteps(path string, f fakeScan, n int) []adapterproto.Measurement {
	var out []adapterproto.Measurement
	for _, p := range f.Points {
		for _, in := range f.Inputs {
			for _, d := range [][2]string{{"up", "11"}, {"down", "9"}} {
				out = append(out, adapterproto.Measurement{
					Target: filepath.Base(path), Path: path, Point: p, Input: in, Step: "1", Direction: d[0],
					Outputs: map[string]adapterproto.OutputChange{"fee": {Base: "10", Value: d[1]}},
				})
			}
		}
	}
	return out[:n]
}

func scanOrder(t *testing.T, rec string) []string {
	t.Helper()
	return strings.Fields(readFile(t, filepath.Join(rec, "order")))
}

func TestCampaignPairsDeclarationsByName(t *testing.T) {
	t.Parallel()
	d := fakeScan{Points: []string{"p"}, Inputs: []string{"n"}}
	src := scanFile(t, d)
	f := fakeUnits(t, []string{""}, []string{"fast-check", "vitest"}, map[string]string{
		"src/a.sensitivity.ts": src, "src/a.sensitivity.mts": src, "src/a.fuzz.test.ts": fakeFile(t, fakeTest{FailFrom: 2}),
		"src/b.sensitivity.ts": src, "tests/a.sensitivity.ts": src, "src/a.test.sensitivity.ts": src,
		"src/c.ts": "export {};\n", "src/c.sensitivity.ts": scanFile(t, fakeScan{Malformed: "it does not export an object named steps"}),
		"src/d.ts": "export {};\n", "src/e.tsx": "export {};\n", "src/e.sensitivity.ts": scanFile(t, fakeScan{Points: d.Points, Inputs: d.Inputs, Errors: map[string]string{"p/first": "no rates"}}),
	})
	// An ignored file is not in the copy.
	writeTree(t, f.root, map[string]string{"src/d.sensitivity.ts": src, ".git/info/exclude": "src/d.sensitivity.ts\n"})
	cache := filepath.Join(t.TempDir(), "coverage")
	got := campaignCall{campaignFixture: f, scope: adapterkit.Scope{{Path: "src/a.ts"}, {Path: "src/c.ts"}, {Path: "src/d.ts"}, {Path: "src/e.tsx"}}, cache: cache, budget: time.Minute}.run(t)
	got.wantTargets(t, map[string]string{
		"src/a.sensitivity.ts": "ran", "src/a.sensitivity.mts": "ran", "src/a.fuzz.test.ts": "ran", "src/c.sensitivity.ts": "not-run", "src/e.sensitivity.ts": "failing",
	})
	got.wantReason(t, "src/c.sensitivity.ts", "malformed", "named steps")
	got.wantReason(t, "src/e.sensitivity.ts", `"p"`, "no rates")
	for path, x := range got.targets {
		if x.FoundBy != "name" {
			t.Errorf("%s found by %q, want name", path, x.FoundBy)
		}
	}
	for _, path := range []string{"src/a.sensitivity.ts", "src/a.sensitivity.mts"} {
		if ms := got.measured(path); !reflect.DeepEqual(ms, fakeSteps(path, d, 2)) {
			t.Errorf("%s: %+v", path, ms)
		}
	}
	wantNoFiles(t, cache, "no coverage was gathered")
}

// The scan stops in the step that raises days at the second point, after 6 of its 8 steps. The property's
// file comes first by name.
func TestCampaignKeepsTheStepsOfACutOffScan(t *testing.T) {
	t.Parallel()
	d := fakeScan{Lines: []int{2}, Points: []string{"start", "end"}, Inputs: []string{"rate", "days"}, Hangs: "end/days/up"}
	f := fakeUnits(t, []string{""}, withCoverage, map[string]string{
		"src/a.test.ts": fakeFile(t, fakeTest{Lines: []int{2}, FailFrom: 2}), "tests/z.sensitivity.ts": scanFile(t, d),
	})
	rec := t.TempDir()
	got := campaignCall{campaignFixture: f, scope: scopedA, record: rec, budget: 16 * time.Second}.run(t)
	got.wantTargets(t, map[string]string{"src/a.test.ts": "ran", "tests/z.sensitivity.ts": "ran"})
	x := got.targets["tests/z.sensitivity.ts"]
	if x.StepsRun != 6 || x.StepsDeclared != 8 || x.FoundBy != "coverage" {
		t.Errorf("%+v; the scan completed 6 of 8 steps before its share ended", x)
	}
	if ms := got.measured(x.Path); !reflect.DeepEqual(ms, fakeSteps(x.Path, d, 6)) {
		t.Errorf("measurements %+v", ms)
	}
	// Discovery, then the campaign: the round that fails and its replay.
	want := []string{"a.test.ts", "z.sensitivity.ts", "z.sensitivity.ts", "a.test.ts", "a.test.ts"}
	if order := scanOrder(t, rec); !slices.Equal(order, want) {
		t.Errorf("processes %v, want %v; scans run before other targets", order, want)
	}
	checkGone(t, filepath.Join(rec, "worker.pid"))
}

// Both units hold scoped files. A second campaign reuses the coverage and must not lose what the first
// one learned.
func TestCampaignScansAgainWithTheCache(t *testing.T) {
	t.Parallel()
	step := fakeScan{Lines: []int{2}, Points: []string{"p", "q"}, Inputs: []string{"n"}, Errors: map[string]string{"q/n/up": "cannot read @/data/rates.csv"}}
	red := map[string]string{"q/first": "cannot read @/data/rates.csv"}
	with := func(change func(*fakeScan)) string {
		d := fakeScan{Lines: []int{2}, Points: []string{"p", "q"}, Inputs: []string{"n"}}
		change(&d)
		return scanFile(t, d)
	}
	f := fakeUnits(t, []string{"", "packages/p/"}, withCoverage, map[string]string{
		"src/a.sensitivity.ts":               scanFile(t, step),
		"checks/beside.sensitivity.ts":       with(func(d *fakeScan) { d.Lines = []int{1} }),
		"checks/redbeside.sensitivity.ts":    with(func(d *fakeScan) { d.Lines, d.Errors = []int{1}, red }),
		"checks/red.sensitivity.ts":          with(func(d *fakeScan) { d.Errors = red }),
		"checks/dies.sensitivity.ts":         with(func(d *fakeScan) { d.Dies = "q/first" }),
		"checks/exits.sensitivity.ts":        with(func(d *fakeScan) { d.Exits = true }),
		"packages/p/tests/in.sensitivity.ts": with(func(d *fakeScan) { d.Dies = "q/n/down" }),
	})
	const nested = "packages/p/tests/in.sensitivity.ts"
	scope := adapterkit.Scope{scopedA[0], {Path: "packages/p/src/a.ts"}}
	cache := filepath.Join(t.TempDir(), "coverage")
	campaign := func() (campaignResult, []string) {
		rec := t.TempDir()
		got := campaignCall{campaignFixture: f, scope: scope, cache: cache, record: rec, budget: time.Minute}.run(t)
		for i := range got.Targets {
			got.Targets[i].Seconds = 0
		}
		return got, scanOrder(t, rec)
	}
	first, gathered := campaign()
	first.wantTargets(t, map[string]string{
		"src/a.sensitivity.ts": "ran", nested: "ran", "checks/red.sensitivity.ts": "failing", "checks/dies.sensitivity.ts": "failing", "checks/exits.sensitivity.ts": "failing",
	})
	first.wantReason(t, "checks/red.sensitivity.ts", `"q"`, "cannot read data/rates.csv")
	first.wantReason(t, "checks/dies.sensitivity.ts", `"q"`, "signal")
	first.wantReason(t, "checks/exits.sensitivity.ts", "exited 3")

	want := fakeSteps("src/a.sensitivity.ts", step, 4)
	want[2].Outputs, want[2].Error = nil, "cannot read data/rates.csv"
	if ms := first.measured("src/a.sensitivity.ts"); !reflect.DeepEqual(ms, want) {
		t.Errorf("measurements %+v\nwant %+v", ms, want)
	}
	dead := first.measured(nested)
	if x := first.targets[nested]; len(dead) != 4 || !reflect.DeepEqual(dead[:3], fakeSteps(nested, step, 3)) || !strings.Contains(dead[3].Error, "signal") || x.StepsDeclared != 4 {
		t.Errorf("%+v with %+v; the last step ends vitest", x, dead)
	}

	again, reused := campaign()
	if !reflect.DeepEqual(first.Campaign, again.Campaign) {
		t.Errorf("a campaign that reused the coverage reports\n%+v\nwant what the first one reported\n%+v", again.Campaign, first.Campaign)
	}
	slices.Sort(reused)
	inner := slices.DeleteFunc(slices.Clone(gathered), func(name string) bool { return name != "in.sensitivity.ts" })
	if len(gathered) != 7+1+2 || len(inner) != 3 || !slices.Equal(reused, []string{"a.sensitivity.ts", "in.sensitivity.ts"}) {
		t.Errorf("processes %v, then %v; discovery runs each declaration once in each unit that holds it, and a campaign with the coverage only scans", gathered, reused)
	}
	if n := len(savedFiles(t, cache)); n != 2 {
		t.Errorf("%d units cached, want 2", n)
	}
}

// Only the unit at the top holds scoped files, so a nested declaration has no other chance to run.
func TestCampaignScansNestedPackages(t *testing.T) {
	t.Parallel()
	red := map[string]string{"p/first": "no rates"}
	declare := func(d fakeScan) string {
		d.Points, d.Inputs = []string{"p"}, []string{"n"}
		return scanFile(t, d)
	}
	f := fakeUnits(t, []string{""}, withCoverage, map[string]string{
		"packages/p/package.json":                       "{}",
		"packages/p/checks/deep/reaches.sensitivity.ts": declare(fakeScan{Lines: []int{2}}),
		"packages/p/checks/misses.sensitivity.ts":       declare(fakeScan{Lines: []int{1}}),
		"packages/p/checks/deep/alias.sensitivity.ts":   declare(fakeScan{Lines: []int{2}, LoadsIn: "p"}),
		"packages/p/alias.sensitivity.ts":               declare(fakeScan{Lines: []int{2}, LoadsIn: "p"}),
		"packages/p/red.sensitivity.ts":                 declare(fakeScan{Lines: []int{2}, Errors: red}),
		"packages/own/alias.sensitivity.ts":             declare(fakeScan{Lines: []int{2}, LoadsIn: "p"}),
	})
	got := campaignCall{campaignFixture: f, scope: scopedA, budget: time.Minute}.run(t)
	got.wantTargets(t, map[string]string{
		"packages/p/checks/deep/reaches.sensitivity.ts": "ran",
		"packages/p/checks/deep/alias.sensitivity.ts":   "not-run",
		"packages/p/alias.sensitivity.ts":               "not-run",
		"packages/p/red.sensitivity.ts":                 "failing",
		"packages/own/alias.sensitivity.ts":             "failing",
	})
	got.wantReason(t, "packages/p/alias.sensitivity.ts", "config", "no alias @table")
	got.wantReason(t, "packages/own/alias.sensitivity.ts", "no alias @table")
}

func TestCampaignScansADeclarationThatLoadsOnlyInItsOwnUnit(t *testing.T) {
	t.Parallel()
	const nested = "packages/p/checks/alias.sensitivity.ts"
	d := fakeScan{Lines: []int{2}, Points: []string{"p"}, Inputs: []string{"n"}, LoadsIn: "p"}
	f := fakeUnits(t, []string{"", "packages/p/"}, withCoverage, map[string]string{nested: scanFile(t, d)})
	got := campaignCall{campaignFixture: f, scope: adapterkit.Scope{{Path: "src/a.ts"}, {Path: "packages/p/src/a.ts"}}, budget: time.Minute}.run(t)
	got.wantTargets(t, map[string]string{nested: "ran"})
	if ms := got.measured(nested); !reflect.DeepEqual(ms, fakeSteps(nested, d, 2)) {
		t.Errorf("measurements %+v", ms)
	}
}

// Each text is longer than the limit only while it names the copy, so what is left shows that the copy
// went first. A cut before that would leave less, and could end in half a path.
func TestCampaignCutsATextShortWithoutTheCopy(t *testing.T) {
	t.Parallel()
	const places = 1000
	long, short := strings.Repeat("@/x ", places), strings.TrimSpace(strings.Repeat("x ", places))
	scan := func(d fakeScan) string {
		d.Lines, d.Points, d.Inputs = []int{2}, []string{"p"}, []string{"n"}
		return scanFile(t, d)
	}
	f := fakeUnits(t, []string{""}, withCoverage, map[string]string{
		"src/step.sensitivity.ts":  scan(fakeScan{Errors: map[string]string{"p/n/up": long}}),
		"src/base.sensitivity.ts":  scan(fakeScan{Errors: map[string]string{"p/first": long}}),
		"src/exits.sensitivity.ts": scan(fakeScan{Exits: true, Prints: long}),
	})
	if len(f.root)*places < adapterkit.MaxOutput {
		t.Fatalf("%s is too short a path to reach the limit", f.root)
	}
	got := campaignCall{campaignFixture: f, scope: scopedA, budget: time.Minute}.run(t)
	got.wantTargets(t, map[string]string{"src/step.sensitivity.ts": "ran", "src/base.sensitivity.ts": "failing", "src/exits.sensitivity.ts": "failing"})
	if ms := got.measured("src/step.sensitivity.ts"); len(ms) != 2 || ms[0].Error != short {
		t.Errorf("measurements %+v", ms)
	}
	for _, path := range []string{"src/base.sensitivity.ts", "src/exits.sensitivity.ts"} {
		if x := got.targets[path]; !strings.HasSuffix(x.Reason, ": "+short) {
			t.Errorf("%s: reason %q does not end in the whole text", path, x.Reason)
		}
	}
}

// copyText is a text and what is left of it without the copy. bare is set when it ends in the directory
// of the copy itself, which has no name in the work tree.
type copyText struct {
	text, want string
	bare       bool
}

func drawCopyText(t *rapid.T, u *campaignUnit) copyText {
	tail := rapid.SampledFrom([]string{"a.ts", "src/a.ts", "node_modules/x/index.js", "tree/t/a b.ts"}).Draw(t, "tail")
	// The last ones share a start with the copy.
	plain := rapid.OneOf(rapid.StringMatching(`[ -{}~\n\tà-ÿ]{0,12}`), rapid.SampledFrom([]string{
		"/", "$TMPDIR", "tree/", "/t/tree", "src/a.ts:3:1", filepath.Dir(u.dir), filepath.Dir(u.dir) + "/9/tree/" + tail, u.dir[:len(u.dir)-1],
	}))
	before := rapid.SampledFrom([]string{"", "open ", "file://", "(", "\"", "é"}).Draw(t, "before")
	after := rapid.SampledFrom([]string{"", ": no such file", ":3:1)", "\"", "\n"}).Draw(t, "after")
	switch rapid.SampledFrom([]string{"plain", "unit", "tree", "temp", "in temp", "bare"}).Draw(t, "form") {
	case "unit":
		return copyText{text: before + u.unit + "/" + tail + after, want: before + tail + after}
	case "tree":
		return copyText{text: before + u.tree + "/" + tail + after, want: before + tail + after}
	case "temp":
		return copyText{text: before + u.temp() + after, want: before + "$TMPDIR" + after}
	case "in temp":
		return copyText{text: before + u.temp() + "/" + tail + after, want: before + "$TMPDIR/" + tail + after}
	case "bare":
		return copyText{text: before + rapid.SampledFrom([]string{u.unit, u.tree}).Draw(t, "directory") + after, bare: true}
	}
	text := plain.Draw(t, "plain")
	return copyText{text: text, want: text}
}

func TestWithoutCopyDropsOnlyTheCopy(t *testing.T) {
	const mark = "|" // in none of the texts
	rapid.Check(t, func(t *rapid.T) {
		dir := rapid.SampledFrom([]string{"/tmp/assure-campaign-1/0", "/t/tree/1", "/var/my files/t/12"}).Draw(t, "dir")
		tree := filepath.Join(dir, "tree")
		u := &campaignUnit{dir: dir, tree: tree, root: tree, unit: filepath.Join(tree, rapid.SampledFrom([]string{"", "packages/p", "it's a unit"}).Draw(t, "unit"))}
		var texts []string
		parts := rapid.SliceOfN(rapid.Custom(func(t *rapid.T) copyText { return drawCopyText(t, u) }), 1, 6).Draw(t, "parts")
		for _, p := range parts {
			texts = append(texts, p.text)
		}
		text := strings.Join(texts, mark)
		got := strings.Split(u.withoutCopy(text), mark)
		if len(got) != len(parts) {
			t.Fatalf("%q became %q", text, got)
		}
		for i, p := range parts {
			named := strings.Contains(got[i], u.dir) || p.bare && strings.Contains(got[i], "$TMPDIR")
			if named || !p.bare && got[i] != p.want {
				t.Errorf("%q became %q, want %q (the copy itself: %v)", p.text, got[i], p.want, p.bare)
			}
		}
	})
}

func TestCampaignDoesNotTakeAScanWithoutCoverageForOneThatMisses(t *testing.T) {
	s := newStubUnit(t)
	s.lists(t)
	writeTree(t, s.root, map[string]string{"src/a.sensitivity.ts": ""})
	header := `{"points":[{"name":"p","inputs":["n"]}],"steps":[{"input":"n","step":"1"}]}` + "\n" + `{"outputs":{"fee":"1"}}` + "\n"
	writes := filepath.Join(s.dir, "writes")
	writeTree(t, s.dir, map[string]string{"results": header})
	exe(t, writes, "#!/bin/sh\nif [ -n \"$ASSURE_SCAN_FILE\" ]; then cp '"+filepath.Join(s.dir, "results")+"' \"$ASSURE_SCAN_FILE\"; fi\nexec '"+s.bin()+"' \"$@\"\n")
	s.c.tools[s.orig]["vitest"] = resolved{bin: writes}
	cache := t.TempDir()
	got, settled := s.outcomes(t, adapterkit.CampaignArgs{Scope: scopedA, CoverageCache: cache})
	if got["src/a.sensitivity.ts"] != "not-run" || !strings.Contains(settled[0].Reason, "coverage") {
		t.Errorf("%+v; whether the declaration reaches the scope is unknown, and the reason says why", settled)
	}
	wantNoFiles(t, cache, "discovery was incomplete")
	if _, err := os.Stat(filepath.Join(s.orig, "src")); err == nil {
		t.Error("the driver was written into the work tree")
	}
}
