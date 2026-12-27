package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hello-world-bfree/assure/internal/adapterkit"
	"github.com/hello-world-bfree/assure/internal/adapterproto"
)

const feesPy = `from decimal import Decimal


def fee(amount, rate, currency):
    due = amount * rate
    if currency != "USD":
        due += 1
    return min(due, Decimal(500))


def beside(n):
    return n + 1
`

var feesScope = adapterkit.Scope{{Path: "src/fees.py", Ranges: [][2]int{{1, 8}}}}

const (
	importsFees = `import os
import sys
import tempfile
import time

from fees import beside, fee
from tests.record import process, record

`
	goodPoints = "POINTS = {'month_start': {'days': 1}, 'month_end': {'days': 31}}\n"
	goodSteps  = "STEPS = {'days': 1}\n"
	goodRun    = "\n\ndef run(point):\n    return {'fee': fee(point['days'], 2, 'USD')}\n"
)

// goodMeasurements are those of goodPoints, goodSteps and goodRun.
var goodMeasurements = []pyStep{
	{"month_start", "days", "1", "up", outputs{"fee": {"2", "4"}}}, {"month_start", "days", "1", "down", outputs{"fee": {"2", "0"}}},
	{"month_end", "days", "1", "up", outputs{"fee": {"62", "64"}}}, {"month_end", "days", "1", "down", outputs{"fee": {"62", "60"}}},
}

// atMonthEnd fails at the second base point. The scoped lines have run by then.
func atMonthEnd(statement string) string {
	return goodPoints + goodSteps + "\n\ndef run(point):\n    due = fee(point['days'], 2, 'USD')\n    if point['days'] == 31:\n        " + statement + "\n    return {'fee': due, 'days': 1}\n"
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

func (r campaignResult) wantScan(t *testing.T, path, foundBy string, want []pyStep) {
	t.Helper()
	x := r.targets[path+"::"+filepath.Base(path)]
	if x.Kind != "sensitivity" || x.FoundBy != foundBy || x.StepsRun != len(want) || x.StepsDeclared != len(want) {
		t.Errorf("%s: %+v, want %d steps of a target found by %s", path, x, len(want), foundBy)
	}
	wantSteps(t, r.measured(path), want)
}

// scanTargets keys the wanted statuses as a response does.
func scanTargets(statuses map[string]string) map[string]string {
	out := map[string]string{}
	for path, status := range statuses {
		out[path+"::"+filepath.Base(path)] = status
	}
	return out
}

func wantNoCopy(t *testing.T, r campaignResult) {
	t.Helper()
	data, err := json.Marshal(r.Campaign)
	if err != nil {
		t.Fatal(err)
	}
	if i := strings.Index(string(data), "assure-campaign-"); i >= 0 {
		t.Errorf("the response names the copy, which is gone when the user reads it: …%s…", data[max(0, i-80):min(len(data), i+120)])
	}
}

// referenceExample is the declaration that reference.md shows.
func referenceExample(t *testing.T) string {
	t.Helper()
	_, section, ok := strings.Cut(readFile(t, "reference.md"), "\n## Sensitivity targets")
	section, _, _ = strings.Cut(section, "\n## ")
	_, code, fenced := strings.Cut(section, "```python\n")
	code, _, closed := strings.Cut(code, "```")
	if !ok || !fenced || !closed {
		t.Fatal("reference.md has no Python example under \"Sensitivity targets\"")
	}
	return code
}

// longText is over the limit of a reason only while it names the copy, so what is left shows that the copy
// went first. A cut before that would leave less, and could end in half a path.
const longText = "(__file__ + ' ') * 400"

func longTextWithout(path string) string {
	return strings.TrimSpace(strings.Repeat(path+" ", 400))
}

// failingCampaignSteps need the campaign around the driver. The last one ends the process.
var failingCampaignSteps = []struct{ body, says string }{
	{"raise ValueError('no rates in ' + __file__)", "ValueError: no rates in checks/steps_sensitivity.py"},
	{"open(os.path.join(tempfile.gettempdir(), 'x.csv'))", "'$TMPDIR/x.csv'"},
	{"open(os.path.join(os.getcwd(), 'x.csv'))", `directory: "x.csv"`},
	{"raise ValueError('no data in ' + os.getcwd())", "no data in "},
	{"raise ValueError(sys.path)", "ValueError: "},
	{"raise ValueError(" + longText + ")", "ValueError: " + longTextWithout("checks/steps_sensitivity.py")},
	{"os._exit(0)", "exited 0"},
}

func failingCampaignStepsPy() string {
	var point, body strings.Builder
	for i, s := range failingCampaignSteps {
		fmt.Fprintf(&point, "'n%d': 0, ", i)
		fmt.Fprintf(&body, "    if point['n%d'] > 0:\n        %s\n", i, s.body)
	}
	return importsFees + "POINTS = {'p': {" + point.String() + "'last': 0}}\nSTEPS = dict.fromkeys(POINTS['p'], 1)\n\n\ndef run(point):\n" + body.String() + "    return {'fee': fee(1, 2, 'USD')}\n"
}

func TestCampaignScansDeclarations(t *testing.T) {
	t.Parallel()
	recorded := func(name, body string) string {
		return importsFees + goodPoints + goodSteps + "\n\ndef run(point):\n    record('" + name + "', point['days'])\n    " + body + "\n"
	}
	f := newCampaignFixture(t, []string{quotedUnit}, "", map[string]string{
		quotedUnit + "src/fees.py":             feesPy,
		quotedUnit + "tests/record.py":         recordPy,
		quotedUnit + "src/fees_sensitivity.py": referenceExample(t),
		quotedUnit + "checks/exact_sensitivity.py": "import decimal\n" + importsFees + "D = decimal.Decimal\ndecimal.getcontext().prec = 3\nPOINTS = {'p': {'amount': D('100000.01')}}\nSTEPS = {'amount': D('0.001')}\n" +
			"\n\ndef run(point):\n    return {'amount': point['amount'], 'fee': fee(1, 1, 'USD')}\n",
		// Its import runs scoped lines, and its runs do not.
		quotedUnit + "checks/beside_sensitivity.py":     recorded("beside", "return {'x': beside(point['days'])}\n\n\nfee(1, 1, 'EUR')"),
		quotedUnit + "checks/onlyatstep_sensitivity.py": recorded("onlyatstep", "return {'x': beside(point['days']) if point['days'] in (1, 31) else fee(1, 1, 'USD')}"),
		quotedUnit + "checks/redbeside_sensitivity.py":  recorded("redbeside", "raise ValueError(beside(1))"),
		quotedUnit + "checks/good_sensitivity.py":       recorded("good", "return {'fee': fee(point['days'], 2, 'USD')}"),
		quotedUnit + "checks/steps_sensitivity.py":      failingCampaignStepsPy(),
		quotedUnit + "checks/red_sensitivity.py":        importsFees + atMonthEnd("raise ValueError('no rates in ' + __file__)"),
		quotedUnit + "checks/redlong_sensitivity.py":    importsFees + atMonthEnd("raise ValueError("+longText+")"),
		quotedUnit + "checks/redexit_sensitivity.py":    importsFees + atMonthEnd("sys.exit('no rates')"),
		quotedUnit + "checks/reddies_sensitivity.py":    importsFees + atMonthEnd("os._exit(3)"),
		quotedUnit + "checks/redkilled_sensitivity.py":  importsFees + atMonthEnd("print(__file__, flush=True); os.abort()"),
	})
	scope := adapterkit.Scope{{Path: quotedUnit + feesScope[0].Path, Ranges: feesScope[0].Ranges}}
	cache := filepath.Join(t.TempDir(), "coverage")
	campaign := func() (campaignResult, string) {
		rec := t.TempDir()
		got := campaignCall{campaignFixture: f, scope: scope, cache: cache, record: rec, budget: 2 * time.Minute}.run(t)
		for i := range got.Targets {
			got.Targets[i].Seconds = 0
		}
		return got, rec
	}
	got, first := campaign()
	want := map[string]string{}
	for path, status := range map[string]string{
		"src/fees_sensitivity.py": "ran", "checks/exact_sensitivity.py": "ran", "checks/good_sensitivity.py": "ran", "checks/steps_sensitivity.py": "ran",
		"checks/red_sensitivity.py": "failing", "checks/redlong_sensitivity.py": "failing", "checks/redexit_sensitivity.py": "failing",
		"checks/reddies_sensitivity.py": "failing", "checks/redkilled_sensitivity.py": "failing",
	} {
		want[quotedUnit+path] = status
	}
	got.wantTargets(t, scanTargets(want))
	wantNoCopy(t, got)
	t.Run("reference example", func(t *testing.T) {
		got.wantScan(t, quotedUnit+"src/fees_sensitivity.py", "coverage", []pyStep{
			{"below_cap", "amount", "1", "up", outputs{"fee": {"499.98", "500"}}}, {"below_cap", "amount", "1", "down", outputs{"fee": {"499.98", "499.96"}}},
			{"below_cap", "rate", "0.0001", "up", outputs{"fee": {"499.98", "500"}}}, {"below_cap", "rate", "0.0001", "down", outputs{"fee": {"499.98", "497.4801"}}},
			{"small", "amount", "1", "up", outputs{"fee": {"2", "2.02"}}}, {"small", "amount", "1", "down", outputs{"fee": {"2", "1.98"}}},
			{"small", "rate", "0.0001", "up", outputs{"fee": {"2", "2.01"}}}, {"small", "rate", "0.0001", "down", outputs{"fee": {"2", "1.99"}}},
		})
	})
	t.Run("another directory", func(t *testing.T) {
		got.wantScan(t, quotedUnit+"checks/good_sensitivity.py", "coverage", goodMeasurements)
	})
	t.Run("exact Decimal", func(t *testing.T) {
		got.wantScan(t, quotedUnit+"checks/exact_sensitivity.py", "coverage", []pyStep{
			{"p", "amount", "0.001", "up", outputs{"amount": {"100000.01", "100000.011"}, "fee": {"1", "1"}}},
			{"p", "amount", "0.001", "down", outputs{"amount": {"100000.01", "100000.009"}, "fee": {"1", "1"}}},
		})
	})
	t.Run("failing steps", func(t *testing.T) { checkFailingCampaignSteps(t, got) })
	t.Run("failing base points", func(t *testing.T) { checkRedPoints(t, got) })

	again, second := campaign()
	if !reflect.DeepEqual(got.Campaign, again.Campaign) {
		t.Errorf("a campaign that reused the coverage reports\n%+v\nwant what the first one reported\n%+v", again.Campaign, got.Campaign)
	}
	const scan = "1 2 0 1 31 32 30 31"
	for file, want := range map[string]string{
		filepath.Join(first, "good"): "1 31 " + scan, filepath.Join(second, "good"): scan,
		filepath.Join(first, "beside"): "1 31", filepath.Join(first, "onlyatstep"): "1 31", filepath.Join(first, "redbeside"): "1",
	} {
		if ran := strings.Join(strings.Fields(readFile(t, file)), " "); ran != want {
			t.Errorf("%s ran with days %s, want %s; discovery runs the base points, and a scan of a target in reach runs each point, its steps and the point again", filepath.Base(file), ran, want)
		}
	}
	for _, name := range []string{"beside", "onlyatstep", "redbeside"} {
		if files, err := filepath.Glob(filepath.Join(second, name)); err != nil || len(files) > 0 {
			t.Errorf("a campaign with cached coverage ran %s (%v), which misses the scope", name, err)
		}
	}
}

func checkFailingCampaignSteps(t *testing.T, got campaignResult) {
	t.Helper()
	const path = quotedUnit + "checks/steps_sensitivity.py"
	ms, x := got.measured(path), got.targets[path+"::steps_sensitivity.py"]
	// The process ends when the last input that fails is raised. Neither it nor the next one is lowered.
	if want := 2*len(failingCampaignSteps) - 1; len(ms) != want || x.StepsRun != want || x.StepsDeclared != want+3 {
		t.Fatalf("%+v with %d measurements, want %d of %d steps", x, len(ms), want, want+3)
	}
	for i, m := range ms {
		s := failingCampaignSteps[i/2]
		if m.Input != fmt.Sprintf("n%d", i/2) || m.Direction != []string{"up", "down"}[i%2] {
			t.Errorf("measurement %d is %+v", i, m)
		}
		if i%2 == 0 && (!strings.Contains(m.Error, s.says) || len(m.Outputs) > 0) {
			t.Errorf("%s: %+v, want an error that says %q", s.body, m, s.says)
		}
		if i%2 == 1 && m.Error != "" {
			t.Errorf("%+v; the step succeeds, whatever the one before it did", m)
		}
	}
	if long := failingCampaignSteps[5]; ms[10].Error != long.says {
		t.Errorf("a long error lost some of its %d bytes: %d are left", len(long.says), len(ms[10].Error))
	}
}

func checkRedPoints(t *testing.T, got campaignResult) {
	t.Helper()
	for name, says := range map[string]string{
		"red": "ValueError: no rates in checks/red_sensitivity.py", "redlong": longTextWithout("checks/redlong_sensitivity.py"),
		"redexit": "no rates", "reddies": "exited 3", "redkilled": "checks/redkilled_sensitivity.py",
	} {
		path := quotedUnit + "checks/" + name + "_sensitivity.py"
		got.wantReason(t, path+"::"+name+"_sensitivity.py", `"month_end"`, says)
		if ms := got.measured(path); len(ms) > 0 {
			t.Errorf("%s has a failing base point and %d measurements", path, len(ms))
		}
	}
	got.wantReason(t, quotedUnit+"checks/redkilled_sensitivity.py::redkilled_sensitivity.py", "signal")
}

// refusals are the declarations that are not measured.
var refusals = map[string]struct {
	src, status string
	reason      []string
}{
	"no-points":     {goodSteps + goodRun, "not-run", []string{"malformed", "POINTS"}},
	"empty-steps":   {goodPoints + "STEPS = {}\n" + goodRun, "not-run", []string{"malformed", "no steps"}},
	"zero-step":     {goodPoints + "STEPS = {'days': 0}\n" + goodRun, "not-run", []string{"malformed", `"days"`, "0", "positive"}},
	"lacks-input":   {"POINTS = {'month_start': {'days': 1, 'hours': 1}, 'month_end': {'days': 31}}\nSTEPS = {'days': 1, 'hours': 1}\n" + goodRun, "not-run", []string{"malformed", `"hours"`, `"month_end"`}},
	"counts":        {goodPoints + goodSteps + "calls = []\n\n\ndef run(point):\n    calls.append(1)\n    return {'fee': fee(point['days'], 2, 'USD'), 'calls': len(calls)}\n", "not-run", []string{"not repeatable"}},
	"clock":         {goodPoints + goodSteps + "\n\ndef run(point):\n    time.sleep(0.001)\n    return {'fee': fee(point['days'], 2, 'USD'), 'now': time.time_ns()}\n", "not-run", []string{"not repeatable"}},
	"does-not-load": {"import absent_module\n" + goodPoints + goodSteps + goodRun, "failing", []string{"load", "absent_module"}},
	"base-nan":      {atMonthEnd("return {'fee': due, 'days': float('nan')}"), "failing", []string{`"month_end"`, `"days"`, "nan"}},
}

// No unit here has a property, so pytest has nothing of its own to list. The project in packages/p is not
// a unit of the campaign: it holds no scoped file.
func TestCampaignRefusesDeclarations(t *testing.T) {
	t.Parallel()
	const needsTable = "from lib.table import days\n" + importsFees + goodPoints + goodSteps + goodRun
	good := importsFees + goodPoints + goodSteps + goodRun
	files := map[string]string{
		"src/fees.py": feesPy, "tests/record.py": recordPy, "src/good_sensitivity.py": good,
		"packages/p/lib/table.py": "days = 1\n", "packages/own/lib/table.py": "days = 1\n",
		"packages/p/checks/good_sensitivity.py":    good,
		"packages/p/checks/red_sensitivity.py":     importsFees + atMonthEnd("raise ValueError('no rates')"),
		"packages/p/checks/table_sensitivity.py":   needsTable,
		"packages/own/checks/table_sensitivity.py": needsTable,
		"src/ordinary/test_a_sensitivity.py":       good,
	}
	want := map[string]string{
		"src/good_sensitivity.py": "ran", "packages/p/checks/good_sensitivity.py": "ran", "packages/p/checks/red_sensitivity.py": "failing",
		"packages/p/checks/table_sensitivity.py": "not-run", "packages/own/checks/table_sensitivity.py": "failing",
	}
	for name, r := range refusals {
		path := "src/" + name + "_sensitivity.py"
		files[path], want[path] = importsFees+r.src, r.status
	}
	f := newCampaignFixture(t, []string{"", "packages/p/"}, "", files)
	cache := filepath.Join(t.TempDir(), "coverage")
	got := campaignCall{campaignFixture: f, scope: feesScope, cache: cache, budget: 2 * time.Minute}.run(t)
	got.wantTargets(t, scanTargets(want))
	wantNoCopy(t, got)
	got.wantReason(t, "packages/p/checks/table_sensitivity.py::table_sensitivity.py", "project", "No module named 'lib'")
	got.wantReason(t, "packages/own/checks/table_sensitivity.py::table_sensitivity.py", "load", "No module named 'lib'")
	for name, r := range refusals {
		got.wantReason(t, "src/"+name+"_sensitivity.py::"+name+"_sensitivity.py", r.reason...)
	}
	for _, path := range []string{"src/good_sensitivity.py", "packages/p/checks/good_sensitivity.py"} {
		got.wantScan(t, path, "coverage", goodMeasurements)
	}
	if len(got.Measurements) != 2*len(goodMeasurements) {
		t.Errorf("%d measurements, want only those of the two sound declarations", len(got.Measurements))
	}
	wantNoFiles(t, cache, "some declarations could not be measured")
}

const (
	// It runs a scoped line of the project around it, where lib cannot be imported, or one of its own.
	eitherTable = "try:\n    from lib.table import days\nexcept ModuleNotFoundError:\n    from fees import beside as days\n\n    OUTER = True\nelse:\n    OUTER = False\n"

	nestedDeclaration = "\nPOINTS = {'p': {'n': 1}}\nSTEPS = {'n': 1}\n\n\ndef run(point):\n    due = days(point['n'])\n    if OUTER and FAILS:\n        raise ValueError('outer')\n    return {'days': due}\n"
	nestedProperty    = "\nfrom hypothesis import given, strategies as st\n\nfrom record import process\n\n\n@given(st.integers(0, 9))\ndef test_p(n):\n    days(n)\n    assert not (OUTER and FAILS), 'outer'\n    assert OUTER or process(__name__) < 3\n"
)

func nestedProject(t *testing.T, files map[string]string) campaignCall {
	t.Helper()
	files = maps.Clone(files)
	maps.Copy(files, map[string]string{
		"src/fees.py": feesPy, "packages/p/checks/record.py": recordPy, "packages/p/lib/table.py": "def days(n):\n    return n + 10\n",
	})
	return campaignCall{
		campaignFixture: newCampaignFixture(t, []string{"", "packages/p/"}, "", files),
		scope:           adapterkit.Scope{{Path: "src/fees.py"}, {Path: "packages/p/lib/table.py"}}, budget: time.Minute, seed: 7,
	}
}

// Both projects hold scoped files, so both discover the inner one's targets. Only a run in the inner
// project uses its table, which adds 10.
func TestCampaignRunsANestedProjectsTargetsOnceAndInTheirOwnProject(t *testing.T) {
	t.Parallel()
	const dir = "packages/p/checks/"
	passes, fails := eitherTable+"FAILS = False\n", eitherTable+"FAILS = True\n"
	got := nestedProject(t, map[string]string{
		dir + "both_sensitivity.py": passes + nestedDeclaration, dir + "red_sensitivity.py": fails + nestedDeclaration,
		dir + "own_sensitivity.py": "from lib.table import days\n\nOUTER = FAILS = False\n" + nestedDeclaration,
		dir + "test_both.py":       passes + nestedProperty, dir + "test_red.py": fails + nestedProperty,
	}).run(t)
	want := scanTargets(map[string]string{dir + "both_sensitivity.py": "ran", dir + "red_sensitivity.py": "ran", dir + "own_sensitivity.py": "ran"})
	want[dir+"test_both.py::test_p"], want[dir+"test_red.py::test_p"] = "ran", "ran"
	got.wantTargets(t, want)
	for _, name := range []string{"both", "red", "own"} {
		got.wantScan(t, dir+name+"_sensitivity.py", "coverage", []pyStep{
			{"p", "n", "1", "up", outputs{"days": {"11", "12"}}}, {"p", "n", "1", "down", outputs{"days": {"11", "10"}}},
		})
	}
	for _, name := range []string{"test_both.py", "test_red.py"} {
		if c := got.crashers[dir+name+"::test_p"]; !strings.HasPrefix(c.Reproduce, "(cd packages/p && ") {
			t.Errorf("%s: %+v; it fails in a round of its own project, and the command runs there", name, c)
		}
	}
}

func TestCampaignDoesNotCallAFileUncollectableThatItsOwnProjectRan(t *testing.T) {
	t.Parallel()
	const file = "packages/p/checks/test_own.py"
	got := nestedProject(t, map[string]string{file: "from lib.table import days\n\nOUTER = FAILS = False\n" + nestedProperty}).run(t)
	got.wantTargets(t, map[string]string{file + "::test_p": "ran"})
}

func TestCampaignPairsDeclarationsByName(t *testing.T) {
	t.Parallel()
	good := importsFees + goodPoints + goodSteps + goodRun
	f := newCampaignFixture(t, []string{""}, "", map[string]string{
		"src/fees.py": feesPy, "tests/record.py": recordPy, "src/shop/codec.py": "", "src/red.py": "", "src/bad.py": "", "src/hidden.py": "",
		"src/fees_sensitivity.py": good, "tests/shop/codec_sensitivity.py": good,
		"checks/fees_sensitivity.py": good, "src/unscoped_sensitivity.py": good, "src/test_fees_sensitivity.py": good,
		"src/red_sensitivity.py": importsFees + atMonthEnd("raise ValueError('no rates')"),
		"src/bad_sensitivity.py": importsFees + goodPoints + goodRun,
	}).altered(t, func(src, _ string) bool {
		name := filepath.Base(src)
		return strings.Contains(name, "coverage") || strings.HasPrefix(name, "pytest_cov")
	})
	// An ignored file is not in the copy.
	writeTree(t, f.root, map[string]string{"src/hidden_sensitivity.py": good, ".git/info/exclude": "src/hidden_sensitivity.py\n"})
	scope := adapterkit.Scope{{Path: "src/fees.py"}, {Path: "src/shop/codec.py"}, {Path: "src/red.py"}, {Path: "src/bad.py"}, {Path: "src/hidden.py"}}
	got := campaignCall{campaignFixture: f, scope: scope, budget: time.Minute}.run(t)
	got.wantTargets(t, scanTargets(map[string]string{
		"src/fees_sensitivity.py": "ran", "tests/shop/codec_sensitivity.py": "ran", "src/red_sensitivity.py": "failing", "src/bad_sensitivity.py": "not-run",
	}))
	got.wantReason(t, "src/red_sensitivity.py::red_sensitivity.py", `"month_end"`, "no rates")
	got.wantReason(t, "src/bad_sensitivity.py::bad_sensitivity.py", "malformed", "STEPS")
	for path, x := range got.targets {
		if x.FoundBy != "name" {
			t.Errorf("%s found by %q, want name", path, x.FoundBy)
		}
	}
	for _, path := range []string{"src/fees_sensitivity.py", "tests/shop/codec_sensitivity.py"} {
		got.wantScan(t, path, "name", goodMeasurements)
	}
}

// The scan stops in the step that raises days at the second point, after 6 of its 8 steps. The property's
// file comes first by name.
func TestCampaignKeepsTheStepsOfACutOffScan(t *testing.T) {
	t.Parallel()
	const declared = `
POINTS = {"start": {"rate": 5, "days": 10}, "end": {"rate": 7, "days": 20}}
STEPS = {"rate": 1, "days": 1}


def run(point):
    if process("scan") == 2 and point["days"] == 21:
        time.sleep(3600)
    return {"fee": rare(point["rate"]) + point["rate"] * point["days"]}


record("order", "scan")
`
	f := newCampaignFixture(t, []string{""}, "", pyUnit("", map[string]string{
		"tests/test_a.py":        pyImports + "@given(numbers)\ndef test_a(n):\n    rare(n)\n    if process('a') > 1:\n        raise ValueError(n)\n\n\nrecord('order', 'property')\n",
		"tests/z_sensitivity.py": "import time\n\nfrom record import process, record\nfrom src.stages.rounding import rare\n" + declared,
	}))
	rec := t.TempDir()
	got := campaignCall{campaignFixture: f, scope: scopedRare, record: rec, budget: 16 * time.Second, seed: 7}.run(t)
	const scan = "tests/z_sensitivity.py"
	got.wantTargets(t, map[string]string{"tests/test_a.py::test_a": "ran", scan + "::z_sensitivity.py": "ran"})
	if x := got.targets[scan+"::z_sensitivity.py"]; x.StepsRun != 6 || x.StepsDeclared != 8 || x.Kind != "sensitivity" {
		t.Errorf("%+v; the scan completed 6 of 8 steps before its share ended", x)
	}
	wantSteps(t, got.measured(scan), []pyStep{
		{"start", "rate", "1", "up", outputs{"fee": {"50", "60"}}}, {"start", "rate", "1", "down", outputs{"fee": {"50", "40"}}},
		{"start", "days", "1", "up", outputs{"fee": {"50", "55"}}}, {"start", "days", "1", "down", outputs{"fee": {"50", "45"}}},
		{"end", "rate", "1", "up", outputs{"fee": {"140", "160"}}}, {"end", "rate", "1", "down", outputs{"fee": {"140", "120"}}},
	})
	order := strings.Fields(readFile(t, filepath.Join(rec, "order")))
	if want := []string{"property", "scan", "scan", "property"}; len(order) < 4 || !slices.Equal(order[:4], want) {
		t.Errorf("processes %v, want discovery and then the campaign: %v; scans run before other targets", order, want)
	}
	if _, ok := got.crashers["tests/test_a.py::test_a"]; !ok {
		t.Error("the property that runs after the scan found nothing, so its place in the order shows nothing")
	}
}
