package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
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

// The fix adds a declaration that looks like a test file, and one that does not parse. The regression test
// imports the first, so it fails for its own reason only if the declaration is in the base tree.
func TestIntegrationFailOnBaseJudgesOnlyTheRegressionTest(t *testing.T) {
	top := realPyRepo(t, map[string]string{"app/old_sensitivity.py": "DAYS = 1\n"})
	writeTree(t, top, map[string]string{
		"app/parse.py":                    "def parse(s):\n    return int(s or 0)\n",
		"app/old_sensitivity.py":          "DAYS = 2\n\n\ndef test_old():\n    assert True\n",
		"app/parse_sensitivity.py":        "TEXT = ''\n\n\ndef test_x():\n    assert True\n\n\nclass TestX:\n    def test_y(self):\n        assert True\n",
		"app/broken_sensitivity.py":       "def test_z(:\n",
		"tests/test_empty.py":             "from app.old_sensitivity import DAYS\nfrom app.parse import parse\nfrom app.parse_sensitivity import TEXT\n\n\ndef test_empty():\n    assert DAYS == 2\n    assert parse(TEXT) == 0\n",
		"tests/test_parse_sensitivity.py": "def test_ordinary():\n    assert True\n",
	})
	out := t.TempDir()
	j := failOnBaseOf(t, out, runObjectiveIn(t, "VER-FAIL-ON-BASE", out))
	want := map[string]ev.Outcome{"tests/test_empty.py.test_empty": ev.Failed, "tests/test_parse_sensitivity.py.test_ordinary": ev.Passed}
	if got := caseOutcomes(j); !maps.Equal(got, want) {
		t.Errorf("cases %v, want %v; a declaration holds no tests, and a test_*_sensitivity.py is an ordinary test file", got, want)
	}
	if text := failureText(j, "tests/test_empty.py.test_empty"); !strings.Contains(text, "invalid literal for int()") {
		t.Errorf("test_empty fails with %q, want the bug of the base code", text)
	}
}

func TestIntegrationObjectivesNeedNothingOfADeclaration(t *testing.T) {
	const declaration = "app/parse_sensitivity.py"
	top := realPyRepo(t, map[string]string{declaration: "STEPS = {'n': 1}\n"})
	writeTree(t, top, map[string]string{declaration: "STEPS = {'n': 1 + 1}\n"})
	run := func(obj string) (string, runResponse) {
		out := t.TempDir()
		resp := runObjectiveIn(t, obj, out)
		if resp.Environment != nil {
			t.Fatalf("%s: %s", obj, resp.Environment.Message)
		}
		return out, resp
	}
	out, resp := run("VER-MUTATION-CHANGED")
	if rep := readMutationReport(t, out, resp); len(rep.Files) > 0 {
		t.Errorf("mutated %v", slices.Sorted(maps.Keys(rep.Files)))
	}
	out, _ = run("VER-COVERAGE-RESOLUTION")
	if lcov := readFile(t, filepath.Join(out, "coverage.lcov")); strings.Contains(lcov, "sensitivity") {
		t.Errorf("a declaration needs no coverage, but it is in\n%s", lcov)
	}
	out, resp = run("VER-ROBUST-FUZZ")
	if suites := fuzzSuites(t, out, resp); len(suites) > 0 {
		t.Errorf("wants fuzz targets for %v", slices.Sorted(maps.Keys(suites)))
	}
	out = t.TempDir()
	for name := range caseOutcomes(junitOf(t, out, runTestsIn(t, out))) {
		if strings.Contains(name, "sensitivity") {
			t.Errorf("VER-TESTS-PASS ran %s", name)
		}
	}
}

func stubCampaignUnit(t *testing.T) *campaignUnit {
	t.Helper()
	dir := realTempDir(t)
	tree := filepath.Join(dir, "tree")
	writeTree(t, tree, map[string]string{"pyproject.toml": ""})
	return &campaignUnit{mutationTree: mutationTree{dir: dir, tree: tree, unit: tree}, root: tree}
}

func TestDeclarationsAreThoseUnderTheUnit(t *testing.T) {
	u := stubCampaignUnit(t)
	u.unit = filepath.Join(u.tree, "svc")
	u.root = filepath.Join(u.unit, "app")
	writeTree(t, u.tree, map[string]string{
		"above_sensitivity.py":                  "",
		"svc/pyproject.toml":                    "",
		"svc/outside_sensitivity.py":            "",
		"svc/app/a_sensitivity.py":              "",
		"svc/app/.hidden/b c_sensitivity.py":    "",
		"svc/app/test_c_sensitivity.py":         "",
		"svc/app/test_sensitivity.py":           "",
		"svc/app/sensitivity.py":                "",
		"svc/app/d_sensitivity.pyi":             "",
		"svc/app/dsensitivity.py":               "",
		"svc/app/e_sensitivity.py/f.py":         "",
		"svc/app/test_g/latest_sensitivity.py":  "",
		"svc/app/p/pyproject.toml":              "",
		"svc/app/p/src/nested/h_sensitivity.py": "",
	})
	got, err := u.declarations()
	slices.Sort(got)
	want := []string{".hidden/b c_sensitivity.py", "a_sensitivity.py", "p/src/nested/h_sensitivity.py", "test_g/latest_sensitivity.py"}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("%q (%v), want %q", got, err, want)
	}
}

func TestScansWithoutABudgetAreNotRun(t *testing.T) {
	ended, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	covered, settled := stubCampaignUnit(t).firstScans(ended, "coverage", []string{"src/a_sensitivity.py"})
	want := adapterproto.CampaignTarget{Name: "a_sensitivity.py", Path: "src/a_sensitivity.py", FoundBy: "coverage", Kind: "sensitivity", Status: "not-run", Reason: lateDiscovery}
	if len(covered) > 0 || len(settled) != 1 || settled[0] != want {
		t.Errorf("covered %+v, settled %+v, want %+v", covered, settled, want)
	}
}

func drawCopyText(t *rapid.T, u *campaignUnit) (text, want string) {
	tail := rapid.SampledFrom([]string{"a.py", "src/a.py", "tree/t/a b.py"}).Draw(t, "tail")
	before := rapid.SampledFrom([]string{"", "open ", "file://", "('", "\"", "é"}).Draw(t, "before")
	after := rapid.SampledFrom([]string{"", ": no such file", "', 3)", "\"", "\n"}).Draw(t, "after")
	form := func(text, want string) (string, string) { return before + text + after, before + want + after }
	switch rapid.SampledFrom([]string{"plain", "unit", "tree", "temp", "in temp", "own", "bare"}).Draw(t, "form") {
	case "unit":
		return form(u.unit+"/"+tail, tail)
	case "tree":
		return form(u.tree+"/other/"+tail, "other/"+tail)
	case "temp":
		return form(u.temp(), "$TMPDIR")
	case "in temp":
		return form(u.temp()+"/"+tail, "$TMPDIR/"+tail)
	case "own":
		return form(u.dir+"/scan_driver.py", "scan_driver.py")
	case "bare":
		return form(u.unit, adapterkit.RelSlash(u.tree, u.unit))
	}
	// The last ones share a start with the copy.
	plain := rapid.OneOf(rapid.StringMatching(`[ -{}~\n\tà-ÿ]{0,12}`), rapid.SampledFrom([]string{
		"/", "$TMPDIR", "tree/", "/t/tree", "src/a.py:3", filepath.Dir(u.dir), filepath.Dir(u.dir) + "/9/tree/" + tail, u.dir[:len(u.dir)-1],
	})).Draw(t, "plain")
	return plain, plain
}

func TestWithoutCopyDropsOnlyTheCopy(t *testing.T) {
	const mark = "|" // in none of the texts
	rapid.Check(t, func(t *rapid.T) {
		dir := rapid.SampledFrom([]string{"/tmp/assure-campaign-1/0", "/t/tree/1", "/var/my files/t/12"}).Draw(t, "dir")
		tree := filepath.Join(dir, "tree")
		u := &campaignUnit{mutationTree: mutationTree{dir: dir, tree: tree, unit: filepath.Join(tree, rapid.SampledFrom([]string{"", "packages/p", "it's a unit"}).Draw(t, "unit"))}}
		var texts, wants []string
		for range rapid.IntRange(1, 6).Draw(t, "parts") {
			text, want := drawCopyText(t, u)
			texts, wants = append(texts, text), append(wants, want)
		}
		text, want := strings.Join(texts, mark), strings.Join(wants, mark)
		if got := u.withoutCopy(text); got != want {
			t.Errorf("%q became\n%q, want\n%q", text, got, want)
		}
	})
}

// driven is one run of the driver without a campaign.
type driven struct {
	scan   adapterkit.Scan
	output string
	code   int
}

// drive runs the driver on a declaration of the project in dir, as a campaign's scan does: from the unit,
// with it and its src/ on the path.
func drive(t testing.TB, python, dir, declaration string, env ...string) driven {
	t.Helper()
	driver, err := filepath.Abs("scan_driver.py")
	if err != nil {
		t.Fatal(err)
	}
	results := filepath.Join(t.TempDir(), "results")
	cmd := exec.CommandContext(t.Context(), python, driver, filepath.Join(dir, filepath.FromSlash(declaration)), results)
	cmd.Dir = dir
	cmd.Env = append(append(cleanEnv(), "PYTHONDONTWRITEBYTECODE=1", "PYTHONPATH="+dir+string(os.PathListSeparator)+filepath.Join(dir, "src")), env...)
	out, err := cmd.CombinedOutput()
	if cmd.ProcessState == nil {
		t.Fatal(err)
	}
	scan, err := adapterkit.ReadScan(results, declaration, "declaration", false)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return driven{scan: scan, output: string(out), code: cmd.ProcessState.ExitCode()}
}

func driveSource(t testing.TB, python, src string) driven {
	t.Helper()
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"x_sensitivity.py": src})
	return drive(t, python, dir, "x_sensitivity.py")
}

// malformedPy are declarations after a run function that always fails.
var malformedPy = map[string]struct {
	src   string
	names []string
}{
	"no points":            {"STEPS = {'n': 1}", []string{"POINTS"}},
	"list of points":       {"POINTS = [{'n': 1}]\nSTEPS = {'n': 1}", []string{"POINTS"}},
	"no steps":             {"POINTS = {'p': {'n': 1}}", []string{"STEPS"}},
	"list of steps":        {"POINTS = {'p': {'n': 1}}\nSTEPS = ['n']", []string{"STEPS"}},
	"no run":               {"POINTS = {'p': {'n': 1}}\nSTEPS = {'n': 1}\ndel run", []string{"run"}},
	"run is a dict":        {"POINTS = {'p': {'n': 1}}\nSTEPS = {'n': 1}\nrun = {'fee': 1}", []string{"run"}},
	"empty points":         {"POINTS = {}\nSTEPS = {'n': 1}", []string{"no base points"}},
	"empty steps":          {"POINTS = {'p': {'n': 1}}\nSTEPS = {}", []string{"no steps"}},
	"step of 7":            {"POINTS = {'p': {7: 1}}\nSTEPS = {7: 1}", []string{"7", "STEPS"}},
	"text step":            {"POINTS = {'p': {'n': 1}}\nSTEPS = {'n': '1'}", []string{`"n"`, "str"}},
	"None step":            {"POINTS = {'p': {'n': 1}}\nSTEPS = {'n': None}", []string{`"n"`, "NoneType"}},
	"True step":            {"POINTS = {'p': {'n': 1}}\nSTEPS = {'n': True}", []string{`"n"`, "bool"}},
	"complex step":         {"POINTS = {'p': {'n': 1}}\nSTEPS = {'n': 1j}", []string{`"n"`, "complex"}},
	"point named 7":        {"POINTS = {7: {'n': 1}}\nSTEPS = {'n': 1}", []string{"base point", "7"}},
	"point is a number":    {"POINTS = {'p': {'n': 1}, 'q': 31}\nSTEPS = {'n': 1}", []string{`"q"`}},
	"True input":           {"POINTS = {'p': {'n': 1}, 'q': {'n': True}}\nSTEPS = {'n': 1}", []string{`"q"`, `"n"`, "bool"}},
	"text input":           {"POINTS = {'p': {'n': '1'}}\nSTEPS = {'n': 1}", []string{`"p"`, `"n"`, "str"}},
	"None input":           {"POINTS = {'p': {'n': None}}\nSTEPS = {'n': 1}", []string{`"p"`, `"n"`, "NoneType"}},
	"Decimal and float":    {"POINTS = {'p': {'n': Decimal(1)}}\nSTEPS = {'n': 0.5}", []string{`"p"`, `"n"`, "Decimal", "float"}},
	"float and Decimal":    {"POINTS = {'p': {'n': 0.5}}\nSTEPS = {'n': Decimal(1)}", []string{`"p"`, `"n"`, "Decimal", "float"}},
	"missing input":        {"POINTS = {'p': {'n': 1, 'm': 1}, 'q': {'n': 1}}\nSTEPS = {'n': 1, 'm': 1}", []string{`"m"`, `"q"`}},
	"missing at the first": {"POINTS = {'p': {}, 'q': {'n': 1}}\nSTEPS = {'n': 1}", []string{`"n"`, `"p"`}},
	"Decimal of zero":      {"POINTS = {'p': {'n': 1}}\nSTEPS = {'n': Decimal('0.00')}", []string{`"n"`, "0.00", "positive"}},
	"negative Decimal":     {"POINTS = {'p': {'n': 1}}\nSTEPS = {'n': Decimal('-0.5')}", []string{`"n"`, "-0.5", "positive"}},
	"infinite float":       {"POINTS = {'p': {'n': 1}}\nSTEPS = {'n': float('inf')}", []string{`"n"`, "inf", "positive"}},
}

func TestDriverRefusesMalformedDeclarations(t *testing.T) {
	t.Parallel()
	python := testPython(t)
	for name, m := range malformedPy {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := driveSource(t, python, "from decimal import Decimal\n\n\ndef run(point):\n    raise ValueError('ran')\n\n\n"+m.src+"\n")
			if got.scan.Malformed == "" || got.scan.Failure != "" || got.code != 0 {
				t.Fatalf("%+v; the declaration is malformed, whatever run does", got)
			}
			for _, n := range m.names {
				if !strings.Contains(got.scan.Malformed, n) {
					t.Errorf("the problem %q does not name %s", got.scan.Malformed, n)
				}
			}
		})
	}
}

func TestDriverReportsADeclarationThatDoesNotLoad(t *testing.T) {
	t.Parallel()
	python := testPython(t)
	for says, src := range map[string]string{
		"absent_module": "import absent_module\n",
		"SyntaxError":   "def run(:\n",
		"no table":      "raise ValueError('no table')\n",
		"SystemExit":    "import sys\nsys.exit(0)\n",
	} {
		t.Run(says, func(t *testing.T) {
			t.Parallel()
			if got := driveSource(t, python, src).scan; !strings.Contains(got.Failure, "load") || !strings.Contains(got.Failure, says) {
				t.Errorf("%+v, want a failure to load that mentions %s", got, says)
			}
		})
	}
}

// pyNumber is a number as Python source, and its exact value. In a float it is the value of the double.
type pyNumber struct {
	kind, src string
	rat       *big.Rat
}

func rat(t fataler, text string) *big.Rat {
	r, ok := new(big.Rat).SetString(text)
	if !ok {
		t.Fatalf("%q is not a number", text)
	}
	return r
}

func drawNumber(t *rapid.T, kind string, positive bool, label string) pyNumber {
	switch kind {
	case "float":
		f := rapid.OneOf(rapid.SampledFrom([]float64{0.1, 0.2, 1e21, 1e-7, 5e-324, 1}), rapid.Float64Range(1e-9, 1e9)).Draw(t, label)
		return pyNumber{kind, strconv.FormatFloat(f, 'g', -1, 64), new(big.Rat).SetFloat64(f)}
	case "int":
		n := rapid.OneOf(rapid.SampledFrom([]string{"1", "9007199254740993"}), rapid.StringMatching(`[1-9][0-9]{0,40}`)).Draw(t, label)
		if !positive {
			n = rapid.SampledFrom([]string{"", "-"}).Draw(t, label+" sign") + n
		}
		return pyNumber{kind, n, rat(t, n)}
	}
	n := rapid.StringMatching(`[1-9][0-9]{0,40}`).Draw(t, label)
	if !positive {
		n = rapid.SampledFrom([]string{n, "-" + n, "0"}).Draw(t, label+" sign")
	}
	n += "E" + strconv.Itoa(rapid.IntRange(-40, 40).Draw(t, label+" exponent"))
	return pyNumber{kind, "Decimal('" + n + "')", rat(t, n)}
}

func (n pyNumber) plus(m pyNumber, sign int64) *big.Rat {
	if n.kind == "float" || m.kind == "float" {
		a, _ := n.rat.Float64()
		b, _ := m.rat.Float64()
		return new(big.Rat).SetFloat64(a + float64(sign)*b)
	}
	return new(big.Rat).Add(n.rat, new(big.Rat).Mul(m.rat, big.NewRat(sign, 1)))
}

// The declaration lowers the precision, which would round the steps away.
func TestDriverStepsExactly(t *testing.T) {
	t.Parallel()
	python := testPython(t)
	rapid.Check(t, func(rt *rapid.T) {
		kinds := [][2]string{{"Decimal", "Decimal"}, {"Decimal", "int"}, {"int", "int"}, {"int", "Decimal"}, {"float", "float"}, {"float", "int"}}
		type pair struct{ base, step pyNumber }
		var pairs []pair
		var point, steps strings.Builder
		for i := range rapid.IntRange(1, 12).Draw(rt, "inputs") {
			k := rapid.SampledFrom(kinds).Draw(rt, "kinds")
			if k == [2]string{"float", "int"} {
				k[1] = "small int"
			}
			p := pair{base: drawNumber(rt, k[0], false, "base")}
			if k[1] == "small int" {
				n := strconv.Itoa(rapid.IntRange(1, 1000).Draw(rt, "step"))
				p.step = pyNumber{"int", n, rat(rt, n)}
			} else {
				p.step = drawNumber(rt, k[1], true, "step")
			}
			pairs = append(pairs, p)
			fmt.Fprintf(&point, "'n%d': %s, ", i, p.base.src)
			fmt.Fprintf(&steps, "'n%d': %s, ", i, p.step.src)
		}
		prec := rapid.IntRange(1, 28).Draw(rt, "precision")
		got := driveSource(t, python, fmt.Sprintf("import decimal\nfrom decimal import Decimal\n\ndecimal.getcontext().prec = %d\nPOINTS = {'p': {%s}}\nSTEPS = {%s}\n\n\ndef run(point):\n    return dict(point)\n", prec, point.String(), steps.String()))
		ms := got.scan.Measurements
		if len(ms) != 2*len(pairs) || got.scan.Unrepeatable {
			rt.Fatalf("%+v, want %d steps\n%s", got.scan, 2*len(pairs), got.output)
		}
		for i, m := range ms {
			p, sign, direction := pairs[i/2], int64(1), "up"
			if i%2 == 1 {
				sign, direction = -1, "down"
			}
			if m.Input != fmt.Sprintf("n%d", i/2) || m.Direction != direction || m.Error != "" {
				rt.Fatalf("step %d is %+v, want n%d %s", i, m, i/2, direction)
			}
			for j, other := range pairs {
				o, want := m.Outputs[fmt.Sprintf("n%d", j)], other.base.rat
				if j == i/2 {
					want = p.base.plus(p.step, sign)
				}
				// A float is printed with the digits that identify it, not with its exact value.
				if !sameValue(rt, o.Base, other.base.rat, other.base.kind) || !sameValue(rt, o.Value, want, other.base.kind) {
					rt.Fatalf("n%d %s: n%d went from %s to %s, want %s to %s; base %s, step %s, precision %d", i/2, direction, j, o.Base, o.Value, other.base.rat, want, other.base.src, other.step.src, prec)
				}
			}
		}
	})
}

func sameValue(t fataler, text string, want *big.Rat, kind string) bool {
	if kind != "float" {
		return rat(t, text).Cmp(want) == 0
	}
	f, err := strconv.ParseFloat(text, 64)
	return err == nil && new(big.Rat).SetFloat64(f).Cmp(want) == 0
}

const ruinsPy = `import json
import os

POINTS = {
    "start": {"rate": 5, "days": 10, "currency": "USD", "tiers": [1, [2]], "terms": {"caps": [{"at": 1}]}},
    "end": {"rate": 7, "days": 20, "currency": "EUR", "tiers": [3, [4]], "terms": {"caps": [{"at": 9}]}},
}
STEPS = {"rate": 2, "days": 3}


def run(point):
    with open(os.environ["RECORD"], "a") as f:
        f.write(json.dumps(point) + "\n")
    print('{"outputs": {"fee": "1"}}', flush=True)
    os.chdir("/")
    out = {"fee": point["rate"] * point["days"]}
    point["terms"]["caps"][0]["at"] = "ruined"
    point["tiers"][1].append(9)
    point.update(currency="ruined", days=0, added=1)
    del point["rate"]
    return out
`

func TestDriverGivesEachRunItsOwnPoint(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"x_sensitivity.py": ruinsPy})
	record := filepath.Join(t.TempDir(), "runs")
	got := drive(t, testPython(t), dir, "x_sensitivity.py", "RECORD="+record).scan
	if got.Malformed+got.Failure != "" || got.Unrepeatable || got.Declared != 8 {
		t.Fatalf("%+v", got)
	}
	want := []string{
		"USD 1 [2] 5 10", "USD 1 [2] 7 10", "USD 1 [2] 3 10", "USD 1 [2] 5 13", "USD 1 [2] 5 7", "USD 1 [2] 5 10",
		"EUR 9 [4] 7 20", "EUR 9 [4] 9 20", "EUR 9 [4] 5 20", "EUR 9 [4] 7 23", "EUR 9 [4] 7 17", "EUR 9 [4] 7 20",
	}
	var ran []string
	for line := range strings.Lines(readFile(t, record)) {
		var p struct {
			Currency   string
			Rate, Days int
			Tiers      []any
			Terms      struct{ Caps []struct{ At any } }
		}
		if err := json.Unmarshal([]byte(line), &p); err != nil {
			t.Fatal(err)
		}
		ran = append(ran, fmt.Sprint(p.Currency, " ", p.Terms.Caps[0].At, " ", p.Tiers[1], " ", p.Rate, " ", p.Days))
	}
	if !slices.Equal(ran, want) {
		t.Errorf("ran with\n%q, want\n%q; a point runs, then its steps, then the point again, and only the stepped input moves", ran, want)
	}
	wantSteps(t, got.Measurements, []pyStep{
		{"start", "rate", "2", "up", outputs{"fee": {"50", "70"}}}, {"start", "rate", "2", "down", outputs{"fee": {"50", "30"}}},
		{"start", "days", "3", "up", outputs{"fee": {"50", "65"}}}, {"start", "days", "3", "down", outputs{"fee": {"50", "35"}}},
		{"end", "rate", "2", "up", outputs{"fee": {"140", "180"}}}, {"end", "rate", "2", "down", outputs{"fee": {"140", "100"}}},
		{"end", "days", "3", "up", outputs{"fee": {"140", "161"}}}, {"end", "days", "3", "down", outputs{"fee": {"140", "119"}}},
	})
}

type outputs map[string][2]string

type pyStep struct {
	point, input, size, direction string
	outputs                       outputs
}

// wantSteps compares numbers by value: Decimal keeps zeros that the source may or may not have.
func wantSteps(t *testing.T, got []adapterproto.Measurement, want []pyStep) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%d measurements, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		m := got[i]
		same := m.Point == w.point && m.Input == w.input && m.Direction == w.direction && m.Error == "" && rat(t, m.Step).Cmp(rat(t, w.size)) == 0 && len(m.Outputs) == len(w.outputs)
		for name, o := range w.outputs {
			c, ok := m.Outputs[name]
			same = same && ok && rat(t, c.Base).Cmp(rat(t, o[0])) == 0 && rat(t, c.Value).Cmp(rat(t, o[1])) == 0
		}
		if !same {
			t.Errorf("measurement %d is %+v, want %+v", i, m, w)
		}
	}
}

func TestDriverKeepsNamesThatItUsesItself(t *testing.T) {
	t.Parallel()
	names := []string{"point", "run", "changes", "self", "error", "outputs", "malformed", "points", `a "b" \ é`, "\u2028"}
	quoted, err := json.Marshal(names)
	if err != nil {
		t.Fatal(err)
	}
	src := "NAMES = " + string(quoted) + "\nPOINTS = {n: dict.fromkeys(NAMES, 10) for n in NAMES}\nSTEPS = dict.fromkeys(NAMES, 1)\n\n\ndef run(point):\n    return point\n"
	var want []pyStep
	for _, p := range names {
		for _, in := range names {
			for _, d := range [][2]string{{"up", "11"}, {"down", "9"}} {
				o := outputs{}
				for _, n := range names {
					o[n] = [2]string{"10", "10"}
				}
				o[in] = [2]string{"10", d[1]}
				want = append(want, pyStep{p, in, "1", d[0], o})
			}
		}
	}
	wantSteps(t, driveSource(t, testPython(t), src).scan.Measurements, want)
}

// failingRuns are the bodies of a run that fails, and what the error says of it.
var failingRuns = []struct{ body, says string }{
	{"raise ValueError('window overrun')", "ValueError: window overrun"},
	{"raise ValueError", "ValueError"},
	{"1 // 0", "ZeroDivisionError"},
	{"sys.exit('no rates')", "no rates"},
	{"sys.exit(0)", "SystemExit"},
	{"raise Skipped('needs a table')", "needs a table"},
	{"raise Unprintable", "Unprintable"},
	{`raise ValueError('caf\udce9')`, "ValueError: caf"},
	{"recurse()", "RecursionError"},
	{"input()", "EOFError"},
	{"return None", "NoneType"},
	{"return [1]", "list"},
	{"return {1: 2, 'fee': 1}", "output 1"},
	{"return {'fee': None}", `"fee"`},
	{"return {'fee': True}", `"fee" is True`},
	{"return {'fee': 1j}", `"fee"`},
	{"return {'fee': float('nan')}", `"fee" is nan`},
	{"return {'fee': Decimal('-Infinity')}", `"fee" is -Infinity`},
	{"return {'fee': Unprintable()}", "ValueError: unprintable"},
	{"return {}", "no outputs"},
	{"return {'other': 1}", `"fee"`},
}

// One step fails in each way. The step after it, which is the same input lowered, still succeeds.
func TestDriverGoesOnAfterAFailedStep(t *testing.T) {
	t.Parallel()
	src := `import sys
from decimal import Decimal


class Skipped(BaseException):
    pass


class Unprintable(Exception):
    def __str__(self):
        raise ValueError("unprintable")


def recurse():
    recurse()


POINTS = {"p": {%s}}
STEPS = dict.fromkeys(POINTS["p"], 1)


def run(point):
%s    return {"fee": 1}
`
	var point, body strings.Builder
	for i, f := range failingRuns {
		fmt.Fprintf(&point, "'n%d': 0, ", i)
		fmt.Fprintf(&body, "    if point['n%d'] > 0:\n        %s\n", i, f.body)
	}
	got := driveSource(t, testPython(t), fmt.Sprintf(src, point.String(), body.String()))
	ms := got.scan.Measurements
	if len(ms) != 2*len(failingRuns) || got.scan.Unrepeatable || got.code != 0 {
		t.Fatalf("%d steps, want %d: %+v\n%s", len(ms), 2*len(failingRuns), got.scan, got.output)
	}
	for i, f := range failingRuns {
		if up := ms[2*i]; up.Direction != "up" || !strings.Contains(up.Error, f.says) || len(up.Outputs) > 0 {
			t.Errorf("%s: %+v, want an error that says %q", f.body, up, f.says)
		}
		if down := ms[2*i+1]; down.Error != "" || !reflect.DeepEqual(down.Outputs, map[string]adapterproto.OutputChange{"fee": {Base: "1", Value: "1"}}) {
			t.Errorf("after %s: %+v", f.body, down)
		}
	}
}

func TestDriverImportsAsPytestDoes(t *testing.T) {
	t.Parallel()
	python := testPython(t)
	const rest = "\n\nPOINTS = {'p': {'n': 10}}\nSTEPS = {'n': 1}\n\n\ndef run(point):\n    return {'fee': cap(point['n'])}\n"
	const caps = "def cap(n):\n    return min(n, 10)\n"
	files := map[string]string{
		"src/shop/__init__.py": "", "src/shop/deep/__init__.py": "", "src/shop/caps.py": caps,
		"src/shop/deep/relative_sensitivity.py": "from ..caps import cap" + rest,
		"src/shop/sibling_sensitivity.py":       "from .caps import cap" + rest,
		"checks/helper.py":                      "from shop.caps import cap\n",
		"checks/own_sensitivity.py":             "from helper import cap" + rest,
		"checks/src_sensitivity.py":             "from shop.caps import cap" + rest,
		"checks/unit_sensitivity.py":            "from tools.caps import cap" + rest,
		"tools/caps.py":                         caps,
	}
	dir := t.TempDir()
	writeTree(t, dir, files)
	want := []pyStep{{"p", "n", "1", "up", outputs{"fee": {"10", "10"}}}, {"p", "n", "1", "down", outputs{"fee": {"10", "9"}}}}
	for file := range files {
		if !isDeclaration(file) {
			continue
		}
		for name, env := range map[string][]string{"": nil, " with PYTHONSAFEPATH": {"PYTHONSAFEPATH=1"}} {
			t.Run(file+name, func(t *testing.T) {
				t.Parallel()
				got := drive(t, python, dir, file, env...).scan
				if got.Failure != "" {
					t.Fatalf("%s; the reference says that the unit and its src/ are on the path", got.Failure)
				}
				wantSteps(t, got.Measurements, want)
			})
		}
	}
}

// innermost is the documented choice for one target, given its outcome in each unit from the outermost
// in: the innermost unit that could run it decides, and one that could not decides only when no unit could.
// It is -1 when no unit lists the target.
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

// Two targets share a file, and two share a name.
func TestMergeUnitsPrefersTheInnermostUnitThatRunsTheTarget(t *testing.T) {
	keys := []targetKey{{"p/test_a.py", "test_a"}, {"p/test_a.py", "test_b"}, {"p/q/test_a.py", "test_a"}}
	rapid.Check(t, func(t *rapid.T) {
		units := make([]unitTargets, rapid.IntRange(1, 4).Draw(t, "depth"))
		want, got := map[targetKey]string{}, map[targetKey]string{}
		for _, k := range keys {
			outcomes := rapid.SliceOfN(rapid.SampledFrom([]string{"", "ready", "failing", "not-run"}), len(units), len(units)).Draw(t, k.path+" "+k.name)
			for i, o := range outcomes {
				x := pyTarget{u: &campaignUnit{orig: strconv.Itoa(i)}, path: k.path, name: k.name}
				switch o {
				case "":
				case "ready":
					units[i].ready = append(units[i].ready, x)
				default:
					units[i].settled = append(units[i].settled, x.report(o, strconv.Itoa(i)))
				}
			}
			if i := innermost(outcomes); i >= 0 {
				want[k] = outcomes[i] + " in " + strconv.Itoa(i)
			}
		}
		add := func(k targetKey, outcome string) {
			if old, dup := got[k]; dup {
				t.Fatalf("%v is reported as %s and as %s", k, old, outcome)
			}
			got[k] = outcome
		}
		ready, settled := mergeUnits(units)
		for _, r := range ready {
			add(targetKey{r.path, r.name}, "ready in "+r.u.orig)
		}
		for _, x := range settled {
			add(targetKey{x.Path, x.Name}, x.Status+" in "+x.Reason)
		}
		if !maps.Equal(got, want) {
			t.Fatalf("merged to %v, want %v", got, want)
		}
	})
}
