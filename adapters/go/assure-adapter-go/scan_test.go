package main

import (
	"fmt"
	"go/parser"
	"go/token"
	"maps"
	"math"
	"os"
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
)

const declares = "(points map[string]map[string]float64, steps map[string]float64, run func(map[string]float64) (map[string]float64, error))"

// declaration is a sensitivity target as data, so that the generated source and the expected
// measurements come from the same points and steps.
type declaration struct {
	points map[string]map[string]float64
	steps  map[string]float64
}

// source declares the target name. body is the body of its run function, whose parameter is p.
func (d declaration) source(name, body string) string {
	return fmt.Sprintf("\nfunc %s() %s {\n\treturn %#v, %#v, func(p map[string]float64) (map[string]float64, error) {\n%s\n\t}\n}\n",
		name, declares, d.points, d.steps, body)
}

type stepKey struct{ point, input, direction string }

// stepped calls f with the inputs of every step.
func (d declaration) stepped(f func(k stepKey, base, in map[string]float64)) {
	for point, base := range d.points {
		for input, step := range d.steps {
			for direction, delta := range map[string]float64{"up": step, "down": -step} {
				in := maps.Clone(base)
				in[input] = base[input] + delta
				f(stepKey{point, input, direction}, base, in)
			}
		}
	}
}

// check compares every measurement of a target that ran with calc's outputs at the same inputs.
func (d declaration) check(t *testing.T, res campaignResult, path, name string, calc func(map[string]float64) map[string]float64) {
	t.Helper()
	x, got := scanOf(t, res, path, name)
	want := 2 * len(d.points) * len(d.steps)
	if x.Status != "ran" || x.StepsRun != want || x.StepsDeclared != want || len(got) != want {
		t.Fatalf("%s in %s: %+v with %d measurements; each of %d points has every one of %d inputs raised and lowered once", name, path, x, len(got), len(d.points), len(d.steps))
	}
	d.stepped(func(k stepKey, base, in map[string]float64) {
		m, ok := got[k]
		if !ok || m.Error != "" || !sameNumber(m.Step, d.steps[k.input]) {
			t.Errorf("%s in %s: step %+v gave %+v, want a step of %v without an error", name, path, k, m, d.steps[k.input])
			return
		}
		before, after := calc(base), calc(in)
		if !slices.Equal(slices.Sorted(maps.Keys(m.Outputs)), slices.Sorted(maps.Keys(before))) {
			t.Errorf("%s in %s: step %+v has outputs %v, want those of %v", name, path, k, m.Outputs, before)
		}
		for out, o := range m.Outputs {
			if !sameNumber(o.Base, before[out]) || !sameNumber(o.Value, after[out]) {
				t.Errorf("%s in %s: step %+v moved %s from %s to %s, want from %v to %v", name, path, k, out, o.Base, o.Value, before[out], after[out])
			}
		}
	})
}

func sameNumber(text string, want float64) bool {
	got, err := strconv.ParseFloat(text, 64)
	return err == nil && got == want
}

// scanOf finds a sensitivity target by file and name, since both test packages of a directory can
// declare the same name.
func scanOf(t *testing.T, res campaignResult, path, name string) (adapterproto.CampaignTarget, map[stepKey]adapterproto.Measurement) {
	t.Helper()
	at := slices.IndexFunc(res.Targets, func(x adapterproto.CampaignTarget) bool { return x.Path == path && x.Name == name })
	if at < 0 {
		t.Fatalf("%s in %s is not reported; targets are %+v", name, path, res.Targets)
	}
	if k := res.Targets[at].Kind; k != adapterproto.SensitivityTarget {
		t.Errorf("%s in %s has kind %q; without %q, assure reads it as a fuzz target", name, path, k, adapterproto.SensitivityTarget)
	}
	got := map[stepKey]adapterproto.Measurement{}
	for _, m := range res.Measurements {
		if m.Path != path || m.Target != name {
			continue
		}
		k := stepKey{m.Point, m.Input, m.Direction}
		if _, dup := got[k]; dup {
			t.Fatalf("%s in %s has two measurements for %+v; assure rejects such a response", name, path, k)
		}
		got[k] = m
	}
	return res.Targets[at], got
}

const feeSrc = `package core

func Fee(amount, rate, days float64) float64 {
	fee := amount*rate + days
	if fee > 500 {
		return 500
	}
	return fee
}

func Beside(x float64) float64 {
	return x + 1
}
`

var feeScope = adapterkit.ScopeEntry{Path: "core/core.go", Ranges: [][2]int{{3, 9}}}

// echoRun returns its inputs beside the fee, so that every input of every run is checked. It then ruins
// its point, and prints what looks like a result.
const echoRun = `		out := map[string]float64{"fee": %sFee(p["amount"], p["rate"], p["days"])}
		for k, v := range p {
			out["in_"+k] = v
		}
		p["amount"], p["currency"] = 1e9, -1
		delete(p, "rate")
		println("{\"outputs\":{\"fee\":\"1\"}}")
		return out, nil`

func echoOracle(p map[string]float64) map[string]float64 {
	out := map[string]float64{"fee": min(p["amount"]*p["rate"]+p["days"], 500)}
	for k, v := range p {
		out["in_"+k] = v
	}
	return out
}

// The products and sums are exact in binary, so the oracle needs no tolerance.
var (
	insideFee = declaration{
		points: map[string]map[string]float64{
			"below_cap": {"amount": 499, "rate": 1, "days": 0.5, "currency": 3},
			"zero":      {"amount": 0, "rate": 0.25, "days": 0, "currency": -16777217.5},
			"extreme":   {"amount": 1e21, "rate": 0, "days": 1e-7, "currency": 1e-9},
		},
		steps: map[string]float64{"amount": 1, "rate": 0.125, "days": 0.5},
	}
	outsideFee = declaration{
		points: map[string]map[string]float64{"above cap, \"quoted\"": {"amount": 501, "rate": 1, "days": 0, "currency": 7}},
		steps:  map[string]float64{"amount": 2, "currency": 0.25},
	}
	pipeline = declaration{
		points: map[string]map[string]float64{"low": {"amount": 8, "rate": 2, "days": 1}, "high": {"amount": 1000, "rate": 2, "days": 1}},
		steps:  map[string]float64{"amount": 4, "days": 0.5},
	}
	oneDay = declaration{points: map[string]map[string]float64{"first_day": {"days": 1}}, steps: map[string]float64{"days": 1}}
)

const pipelineRun = `		record("run " + fmt.Sprint(p))
		return map[string]float64{"fee": core.Fee(p["amount"], p["rate"], p["days"])}, nil`

const recordSrc = `
func record(s string) {
	f, err := os.OpenFile(os.Getenv("RECORD"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		panic(err)
	}
	fmt.Fprintln(f, s)
	if err := f.Close(); err != nil {
		panic(err)
	}
}
`

const hostileSrc = `package hostile

type json struct{}

type testing struct{}

var os, fmt = 1, 2

const strconv = "x"

func sort() {}
`

// failingSteps are the bodies of targets with one point, days 1, and one step of 1. up and down are
// parts of the errors expected there; "" is a step that succeeds.
var failingSteps = map[string]struct{ body, up, down string }{
	"SensitivityError":    {`if p["days"] < 1 { return nil, errors.New("no days left") }`, "", "no days left"},
	"SensitivityPanic":    {`if p["days"] > 1 { panic("window overrun") }`, "window overrun", ""},
	"SensitivityExit":     {`if p["days"] < 1 { os.Exit(37) }`, "", "37"},
	"SensitivityExitZero": {`if p["days"] < 1 { os.Exit(0) }`, "", "os.Exit(0)"},
	"SensitivityNaN":      {`if p["days"] < 1 { return map[string]float64{"fee": math.NaN()}, nil }`, "", "NaN"},
	"SensitivityInf":      {`if p["days"] != 1 { return map[string]float64{"fee": math.Inf(int(p["days"]) - 1)}, nil }`, "Inf", "-Inf"},
	"SensitivityOmits":    {`if p["days"] < 1 { return map[string]float64{"other": 1}, nil }`, "", `"fee"`},
}

func failingStepsSrc() string {
	var b strings.Builder
	b.WriteString("package steps\n\nimport (\n\t\"errors\"\n\t\"math\"\n\t\"os\"\n\n\t\"example.com/m/core\"\n)\n\nvar _, _, _ = errors.New, math.NaN, os.Exit\n")
	for _, name := range slices.Sorted(maps.Keys(failingSteps)) {
		b.WriteString(oneDay.source(name, failingSteps[name].body+"\n\t\treturn map[string]float64{\"fee\": core.Fee(p[\"days\"], 2, 0)}, nil"))
	}
	return b.String()
}

// referenceExample is the declaration that reference.md shows.
func referenceExample(t *testing.T) string {
	t.Helper()
	doc, err := os.ReadFile("reference.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, ok := strings.Cut(string(doc), "\n## Sensitivity targets")
	section, _, _ = strings.Cut(section, "\n## ")
	_, code, fenced := strings.Cut(section, "```go\n")
	code, _, closed := strings.Cut(code, "```")
	if !ok || !fenced || !closed {
		t.Fatal("reference.md has no Go example under \"Sensitivity targets\"")
	}
	return code
}

// Every target here is measured in discovery, so that a second campaign can reuse the coverage.
func scanModule(t *testing.T) string {
	t.Helper()
	const importCore = "import \"example.com/m/core\"\n"
	coreRun := "\t\treturn map[string]float64{\"fee\": core.Fee(p[\"days\"], 2, 0)}, nil"
	return campaignModule(t, map[string]string{
		".gitignore":   "*.ignored\n",
		"data.ignored": "x\n",
		"core/core.go": feeSrc,
		// Its name puts it where a fuzz target would be looked for, not a declaration.
		"core/core_test.go": "package core\n" + oneDay.source("SensitivityElsewhere", "\t\treturn map[string]float64{\"fee\": Fee(1, 1, 1)}, nil"),
		"core/fee_sensitivity_test.go": "package core\n" + insideFee.source("SensitivityFee", fmt.Sprintf(echoRun, "")) +
			oneDay.source("SensitivityBeside", "\t\treturn map[string]float64{\"x\": Beside(p[\"days\"])}, nil") +
			oneDay.source("SensitivityOnlyAtStep", "\t\tif p[\"days\"] != 1 { Fee(1, 1, 1) }\n\t\treturn p, nil") +
			oneDay.source("Sensitivityless", "\t\treturn map[string]float64{\"fee\": Fee(1, 1, 1)}, nil"),
		"core/outside_sensitivity_test.go": "package core_test\n\n" + importCore + outsideFee.source("SensitivityFee", fmt.Sprintf(echoRun, "core.")),
		"checks/pipeline_sensitivity_test.go": "package checks\n\nimport (\n\t\"fmt\"\n\t\"os\"\n\n\t\"example.com/m/core\"\n)\n" + recordSrc +
			pipeline.source("SensitivityPipeline", pipelineRun),
		"steps/steps_sensitivity_test.go":     failingStepsSrc(),
		"hostile/hostile.go":                  hostileSrc,
		"hostile/hostile_sensitivity_test.go": "package hostile\n\n" + importCore + oneDay.source("SensitivityHostile", coreRun),
		"port/port_sensitivity_test.go":       "package plan9\n\n" + importCore + oneDay.source("SensitivityPort", coreRun),
		"fees/fees.go":                        "package fees\n\nimport \"example.com/m/core\"\n\nfunc Fee(amount, rate float64) float64 { return core.Fee(amount, rate, 0) }\n",
		"fees/fees_sensitivity_test.go":       referenceExample(t),
	})
}

func TestCampaignScans(t *testing.T) {
	t.Parallel()
	root := scanModule(t)
	before := treeState(t, root)
	cache := filepath.Join(t.TempDir(), "coverage")
	campaign := func() (campaignResult, []string) {
		rec := filepath.Join(t.TempDir(), "record")
		// Every scan here ends by itself, so the budget is only the limit for a slow machine.
		res := campaignCall{root: root, scope: writeScope(t, adapterkit.Scope{feeScope}), cache: cache, budget: 10 * time.Minute, seed: 3, env: []string{"RECORD=" + rec}}.run(t)
		data, err := os.ReadFile(rec)
		if err != nil {
			t.Fatal(err)
		}
		return res, strings.Split(strings.TrimSpace(string(data)), "\n")
	}
	got, first := campaign()
	again, second := campaign()
	if after := treeState(t, root); after != before {
		t.Errorf("the campaigns changed the work tree:\nbefore:\n%s\nafter:\n%s", before, after)
	}

	t.Run("selection", func(t *testing.T) { checkSelection(t, got) })
	t.Run("measurements", func(t *testing.T) {
		insideFee.check(t, got, "core/fee_sensitivity_test.go", "SensitivityFee", echoOracle)
		outsideFee.check(t, got, "core/outside_sensitivity_test.go", "SensitivityFee", echoOracle)
		pipeline.check(t, got, "checks/pipeline_sensitivity_test.go", "SensitivityPipeline", func(p map[string]float64) map[string]float64 {
			return map[string]float64{"fee": min(p["amount"]*p["rate"]+p["days"], 500)}
		})
	})
	t.Run("names that clash with the driver", func(t *testing.T) {
		double := func(p map[string]float64) map[string]float64 { return map[string]float64{"fee": 2 * p["days"]} }
		oneDay.check(t, got, "hostile/hostile_sensitivity_test.go", "SensitivityHostile", double)
		oneDay.check(t, got, "port/port_sensitivity_test.go", "SensitivityPort", double)
	})
	t.Run("reference example", func(t *testing.T) { checkReferenceExample(t, got) })
	t.Run("failed steps", func(t *testing.T) { checkFailedSteps(t, got) })
	t.Run("runs", func(t *testing.T) { checkRuns(t, first, second) })
	t.Run("coverage reused", func(t *testing.T) {
		for _, c := range []*campaignResult{&got, &again} {
			for i := range c.Targets {
				c.Targets[i].Seconds = 0
			}
		}
		if !reflect.DeepEqual(got.Campaign, again.Campaign) {
			t.Errorf("a campaign that reused the coverage reports\n%+v\nwant what the first one reported\n%+v", again.Campaign, got.Campaign)
		}
	})
}

func checkSelection(t *testing.T, got campaignResult) {
	t.Helper()
	want := []string{
		"checks/pipeline_sensitivity_test.go SensitivityPipeline", "core/fee_sensitivity_test.go SensitivityFee",
		"core/outside_sensitivity_test.go SensitivityFee", "fees/fees_sensitivity_test.go SensitivityFee",
		"hostile/hostile_sensitivity_test.go SensitivityHostile", "port/port_sensitivity_test.go SensitivityPort",
	}
	for name := range failingSteps {
		want = append(want, "steps/steps_sensitivity_test.go "+name)
	}
	var ids []string
	for _, x := range got.Targets {
		ids = append(ids, x.Path+" "+x.Name)
	}
	slices.Sort(want)
	slices.Sort(ids)
	if !slices.Equal(ids, want) {
		t.Errorf("targets %q, want %q; SensitivityBeside and SensitivityOnlyAtStep reach no scoped line at their base points, "+
			"SensitivityElsewhere is not in a declaration file, and Sensitivityless is not named as a target", ids, want)
	}
}

func checkFailedSteps(t *testing.T, got campaignResult) {
	t.Helper()
	for name, want := range failingSteps {
		x, ms := scanOf(t, got, "steps/steps_sensitivity_test.go", name)
		if x.Status != "ran" || x.StepsRun != 2 || x.StepsDeclared != 2 || len(ms) != 2 {
			t.Errorf("%s: %+v with %+v; a step that fails is a measured step", name, x, ms)
		}
		for direction, text := range map[string]string{"up": want.up, "down": want.down} {
			m := ms[stepKey{"first_day", "days", direction}]
			if (text == "") != (m.Error == "") || !strings.Contains(m.Error, text) || (m.Error == "") != (len(m.Outputs) == 1) {
				t.Errorf("%s: days %s gave %+v, want an error with %q, or the output if that is empty", name, direction, m, text)
			}
		}
	}
}

// checkReferenceExample expects the cap of feeSrc, which fees.Fee calls, to show at below_cap.
func checkReferenceExample(t *testing.T, got campaignResult) {
	x, ms := scanOf(t, got, "fees/fees_sensitivity_test.go", "SensitivityFee")
	if x.Status != "ran" || x.StepsRun != 8 || x.StepsDeclared != 8 {
		t.Fatalf("%+v; the example declares two points and two steps", x)
	}
	for k, want := range map[stepKey][2]float64{
		{"below_cap", "amount", "up"}: {499.98, 500},
		{"below_cap", "rate", "up"}:   {499.98, 500},
		{"small", "amount", "down"}:   {2, 1.98},
		{"small", "rate", "down"}:     {2, 1.99},
	} {
		o := ms[k].Outputs["fee"]
		for i, text := range []string{o.Base, o.Value} {
			if f, err := strconv.ParseFloat(text, 64); err != nil || math.Abs(f-want[i]) > 1e-9 {
				t.Errorf("step %+v moved the fee from %q to %q, want %v", k, o.Base, o.Value, want)
			}
		}
	}
}

// checkRuns takes the inputs of every run of the pipeline target in a campaign that gathered coverage
// and in one that reused it.
func checkRuns(t *testing.T, first, second []string) {
	run := func(p map[string]float64) string { return "run " + fmt.Sprint(p) }
	var base []string
	size := 2 + 2*len(pipeline.steps)
	if len(second) != size*len(pipeline.points) {
		t.Fatalf("the scan ran %q; each point runs, then its steps, then the point again", second)
	}
	for _, p := range pipeline.points {
		base = append(base, run(p))
		want := []string{run(p), run(p)}
		pipeline.stepped(func(_ stepKey, from, in map[string]float64) {
			if maps.Equal(from, p) {
				want = append(want, run(in))
			}
		})
		at := max(slices.Index(second, run(p)), 0)
		got := slices.Clone(second[at:min(at+size, len(second))])
		if got[0] != run(p) || got[len(got)-1] != run(p) {
			t.Errorf("runs %q do not start and end at the base point %v", got, p)
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("runs %q, want %q", got, want)
		}
	}
	slices.Sort(base)
	discovery := slices.Sorted(slices.Values(first[:min(len(base), len(first))]))
	if !slices.Equal(discovery, base) || !slices.Equal(first[len(discovery):], second) {
		t.Errorf("the first campaign ran %q; discovery runs only the base points, and the scan then runs %q", first, second)
	}
}

const badSrc = `package bad

func Day(d float64) float64 { return d }
`

// refusals are the declarations that are not measured. body is that of the declaring function.
var refusals = map[string]struct {
	body, status string
	reason       []string
}{
	"SensitivityNoPoints":     {`return nil, steps, run`, "not-run", []string{"malformed", "points"}},
	"SensitivityNoSteps":      {`return points, map[string]float64{}, run`, "not-run", []string{"malformed", "steps"}},
	"SensitivityZeroStep":     {`return points, map[string]float64{"days": 0}, run`, "not-run", []string{"malformed", `"days"`, "positive"}},
	"SensitivityNegativeStep": {`return points, map[string]float64{"days": -0.5}, run`, "not-run", []string{"malformed", `"days"`, "-0.5"}},
	"SensitivityNaNStep":      {`return points, map[string]float64{"days": math.NaN()}, run`, "not-run", []string{"malformed", `"days"`, "NaN"}},
	"SensitivityLacksInput":   {`return points, map[string]float64{"days": 1, "hours": 1}, run`, "not-run", []string{"malformed", `"hours"`, "month_"}},
	"SensitivityNilRun":       {`return points, steps, nil`, "not-run", []string{"malformed", "run function"}},
	"SensitivityClock": {`return points, steps, func(p map[string]float64) (map[string]float64, error) { calls++; return map[string]float64{"at": Day(calls)}, nil }`,
		"not-run", []string{"not repeatable"}},
	"SensitivityDeclarationPanics": {`panic("no table")`, "failing", []string{"no table"}},
	"SensitivityDeclarationExits":  {`os.Exit(37); return`, "failing", []string{"37"}},
	"SensitivityBaseError":         {atMonthEnd(`return nil, errors.New("no rates")`), "failing", []string{`"month_end"`, "no rates"}},
	"SensitivityBasePanic":         {atMonthEnd(`panic("no rates")`), "failing", []string{`"month_end"`, "no rates"}},
	"SensitivityBaseExit":          {atMonthEnd(`os.Exit(37)`), "failing", []string{`"month_end"`, "37"}},
	"SensitivityBaseNaN":           {atMonthEnd(`return map[string]float64{"day": 1, "rate": math.NaN()}, nil`), "failing", []string{`"month_end"`, `"rate"`, "NaN"}},
	"SensitivityBaseInf":           {atMonthEnd(`return map[string]float64{"day": 1, "rate": math.Inf(-1)}, nil`), "failing", []string{`"month_end"`, `"rate"`, "-Inf"}},
}

// atMonthEnd is a declaration whose run fails only at the base point month_end.
func atMonthEnd(statement string) string {
	return "return points, steps, func(p map[string]float64) (map[string]float64, error) { if p[\"days\"] == 31 { " + statement + " }; return run(p) }"
}

var wrongSignatures = map[string]string{
	"SensitivityTakesT":    "(t *testing.T)",
	"SensitivityNoResults": "()",
	"SensitivityNoError":   "() (map[string]map[string]float64, map[string]float64, func(map[string]float64) map[string]float64)",
	"SensitivityFloat32":   "() (map[string]map[string]float32, map[string]float64, func(map[string]float64) (map[string]float64, error))",
	"SensitivityGeneric":   "[T any]() " + declares,
}

const brokenFile = "broken/broken_sensitivity_test.go"

// brokenTargets are declared around a syntax error, so their package does not build.
var brokenTargets = []string{"SensitivityBefore", "SensitivityBroken", "SensitivityAfter"}

func unparsableSrc() string {
	const body = "\t\treturn p, nil"
	return "package broken\n" + oneDay.source("SensitivityBefore", body) + oneDay.source("SensitivityBroken", "\t\t(") +
		oneDay.source("SensitivityAfter", body) + "\nfunc SensitivityWrong() {}\n"
}

func badModule(t *testing.T) string {
	t.Helper()
	var b strings.Builder
	b.WriteString(`package bad

import (
	"errors"
	"math"
	"os"
	"testing"
)

var _ = errors.New

var calls float64

var points = map[string]map[string]float64{"month_start": {"days": 1}, "month_end": {"days": 31}}

var steps = map[string]float64{"days": 1}

func run(p map[string]float64) (map[string]float64, error) { return map[string]float64{"day": Day(p["days"])}, nil }

`)
	b.WriteString("func SensitivityGood() " + strings.NewReplacer("points ", "_ ", "steps ", "_ ", "run ", "_ ").Replace(declares) + " { return points, steps, run }\n")
	for name, r := range refusals {
		fmt.Fprintf(&b, "\nfunc %s() %s {\n\t%s\n}\n", name, strings.NewReplacer("points ", "_ ", "steps ", "_ ", "run ", "_ ").Replace(declares), r.body)
	}
	for name, signature := range wrongSignatures {
		fmt.Fprintf(&b, "\nfunc %s%s { panic(\"never called\") }\n", name, signature)
	}
	return campaignModule(t, map[string]string{"bad.go": badSrc, "bad_sensitivity_test.go": b.String(), brokenFile: unparsableSrc()})
}

func TestCampaignRefusesDeclarations(t *testing.T) {
	t.Parallel()
	const file = "bad_sensitivity_test.go"
	got := campaignCall{root: badModule(t), scope: writeScope(t, adapterkit.Scope{{Path: "bad.go"}}), budget: 10 * time.Minute}.run(t)
	good := declaration{points: map[string]map[string]float64{"month_start": {"days": 1}, "month_end": {"days": 31}}, steps: map[string]float64{"days": 1}}
	good.check(t, got, file, "SensitivityGood", func(p map[string]float64) map[string]float64 { return map[string]float64{"day": p["days"]} })
	check := func(name, status string, reason ...string) {
		x, ms := scanOf(t, got, file, name)
		if x.Status != status || len(ms) > 0 {
			t.Errorf("%s: %+v with %d measurements, want %s and none", name, x, len(ms), status)
		}
		for _, part := range reason {
			if !strings.Contains(x.Reason, part) {
				t.Errorf("%s: reason %q does not mention %q", name, x.Reason, part)
			}
		}
	}
	for name, r := range refusals {
		check(name, r.status, r.reason...)
	}
	for name := range wrongSignatures {
		check(name, "not-run", "malformed", "signature", "func() (map[string]map[string]float64, map[string]float64, func(map[string]float64) (map[string]float64, error))")
	}
	// decodeCampaign fails on a target listed twice.
	for _, name := range brokenTargets {
		if x, _ := scanOf(t, got, brokenFile, name); x.Status != "not-run" || !strings.Contains(x.Reason, "does not build") || !strings.Contains(x.Reason, "broken_sensitivity_test.go:") {
			t.Errorf("%s: %+v, want not-run with the compiler's message", name, x)
		}
	}
	if x, _ := scanOf(t, got, brokenFile, "SensitivityWrong"); x.Status != "not-run" || !strings.Contains(x.Reason, "malformed") {
		t.Errorf("SensitivityWrong: %+v, want not-run for its signature", x)
	}
	if want := 1 + len(refusals) + len(wrongSignatures) + len(brokenTargets) + 1; len(got.Targets) != want {
		t.Errorf("%d targets, want %d: %v", len(got.Targets), want, got.names())
	}
}

const slowFuzzSrc = `package slow

import (
	"os"
	"slices"
	"testing"
)

func FuzzFirstByName(f *testing.F) {
	f.Add([]byte("a"))
	f.Fuzz(func(t *testing.T, b []byte) {
		Day(1)
		if slices.Contains(os.Args, "-test.fuzzworker") {
			record("fuzz")
		}
		if string(b) != "a" {
			t.Fatal("any new input fails, which ends this target's share early")
		}
	})
}
`

// The scan's tenth run never ends. Two points of four steps make that the third step of the second
// point, so six steps are complete.
func TestCampaignKeepsStepsOfACutOffScan(t *testing.T) {
	t.Parallel()
	d := declaration{
		points: map[string]map[string]float64{"start": {"days": 1, "rate": 2}, "end": {"days": 31, "rate": 4}},
		steps:  map[string]float64{"days": 1, "rate": 0.5},
	}
	const file = "z_sensitivity_test.go"
	root := campaignModule(t, map[string]string{
		"slow.go":   "package slow\n\nfunc Day(d float64) float64 { return d }\n",
		"a_test.go": slowFuzzSrc,
		file: "package slow\n\nimport (\n\t\"fmt\"\n\t\"os\"\n\t\"time\"\n)\n\nvar runs int\n" + recordSrc + d.source("SensitivitySlow",
			"\t\trecord(\"scan\")\n\t\tif runs++; runs == 10 { time.Sleep(3 * time.Minute) }\n\t\treturn map[string]float64{\"due\": Day(p[\"days\"]) * p[\"rate\"]}, nil"),
	})
	before := treeState(t, root)
	rec := filepath.Join(t.TempDir(), "record")
	got := campaignCall{root: root, scope: writeScope(t, adapterkit.Scope{{Path: "slow.go"}}), budget: 45 * time.Second, env: []string{"RECORD=" + rec}}.run(t)
	if after := treeState(t, root); after != before {
		t.Errorf("the campaign changed the work tree:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	x, ms := scanOf(t, got, file, "SensitivitySlow")
	if x.Status != "ran" || x.StepsRun != 6 || x.StepsDeclared != 8 || len(ms) != 6 {
		t.Fatalf("%+v with %d measurements; the scan completed 6 of 8 steps before its share ended", x, len(ms))
	}
	due := func(p map[string]float64) float64 { return p["days"] * p["rate"] }
	d.stepped(func(k stepKey, base, in map[string]float64) {
		m, ok := ms[k]
		if o := m.Outputs["due"]; ok && (m.Error != "" || !sameNumber(o.Base, due(base)) || !sameNumber(o.Value, due(in))) {
			t.Errorf("step %+v gave %+v, want %v to %v", k, m, due(base), due(in))
		}
	})
	wantTarget(t, got, "FuzzFirstByName", "a_test.go", "ran")
	order := slices.Compact(readLines(t, rec))
	if !slices.Equal(order, []string{"scan", "fuzz"}) {
		t.Errorf("runs in order %v; sensitivity targets come before fuzz targets", order)
	}
}

const (
	pointsType = "map[string]map[string]float64"
	mapType    = "map[string]float64"
)

// grouped joins the names of neighbors that have the same type, as in "a, b int".
func grouped(names, types []string) (outNames, outTypes []string) {
	for i, typ := range types {
		if last := len(outTypes) - 1; last >= 0 && outTypes[last] == typ {
			outNames[last] += ", " + names[i]
			continue
		}
		outNames, outTypes = append(outNames, names[i]), append(outTypes, typ)
	}
	return outNames, outTypes
}

// drawList draws a way to write a parameter or result list. Go names all the entries of a list or none.
func drawList(t *rapid.T, label string, names, types []string) string {
	style := rapid.SampledFrom([]string{"unnamed", "named", "blank"}).Draw(t, label)
	if style == "named" && len(types) > 1 && rapid.Bool().Draw(t, label+" grouped") {
		names, types = grouped(names, types)
	}
	multiline := rapid.Bool().Draw(t, label+" on lines")
	var out []string
	for i, typ := range types {
		switch style {
		case "named":
			typ = names[i] + " " + typ
		case "blank":
			typ = "_ " + typ
		}
		if multiline {
			typ = "\n\t" + typ + ", // " + names[i] + "\n"
		} else if i < len(types)-1 {
			typ += ", "
		}
		out = append(out, typ)
	}
	return "(" + strings.Join(out, "") + ")"
}

// drawSignature draws a way to write the documented signature, or one that differs from it in one place.
func drawSignature(t *rapid.T) (text string, valid bool) {
	wrong := rapid.SampledFrom([]string{"", "", "", "type parameter", "parameter", "points", "steps", "swapped", "missing", "extra", "steps twice",
		"run parameter", "run takes two", "run variadic", "run result", "run error", "run without error", "run pointer"}).Draw(t, "wrong")
	pick := func(at, right, other string) string {
		if wrong == at {
			return other
		}
		return right
	}
	runParams := []string{pick("run variadic", pick("run parameter", mapType, "map[string]int"), "..."+mapType)}
	if wrong == "run takes two" {
		runParams = append(runParams, mapType)
	}
	runResults := []string{pick("run result", mapType, "map[string]any"), pick("run error", "error", "string")}
	if wrong == "run without error" {
		runResults = runResults[:1]
	}
	run := pick("run pointer", "", "*") + "func" + drawList(t, "run parameters", []string{"p", "q"}, runParams) + " " + drawList(t, "run results", []string{"out", "err"}, runResults)
	results := []string{pick("points", pointsType, "map[string]map[string]int"), pick("steps", mapType, "map[string]float32"), run}
	switch wrong {
	case "swapped":
		results[0], results[1] = results[1], results[0]
	case "missing":
		results = results[1:]
	case "steps twice":
		results = slices.Insert(results, 1, mapType)
	case "extra":
		results = append(results, "error")
	}
	return pick("type parameter", "", "[T any]") + pick("parameter", "()", "(n int)") + " " + drawList(t, "results", []string{"points", "steps", "run", "more"}, results), wrong == ""
}

// drawnFile is the functions of a test file, and which of them declare a sensitivity target.
type drawnFile struct {
	decls            []string
	names, malformed []string
	tests            int
}

func drawFile(t *rapid.T) (d drawnFile) {
	for i := range rapid.IntRange(0, 6).Draw(t, "functions") {
		signature, valid := drawSignature(t)
		decl := ""
		switch rapid.SampledFrom([]string{"target", "target", "target", "method", "other name", "helper", "test", "fuzz"}).Draw(t, "kind") {
		case "target":
			name := rapid.SampledFrom([]string{"Sensitivity_", "Sensitivity", "SensitivityFee", "SensitivityÉ"}).Draw(t, "name") + fmt.Sprint(i)
			decl = "\nfunc " + name + signature + " { panic(0) }\n"
			if valid {
				d.names = append(d.names, name)
			} else {
				d.malformed = append(d.malformed, name)
			}
		case "method":
			decl = fmt.Sprintf("\nfunc (s suite) Sensitivity%d%s { panic(0) }\n", i, strings.TrimPrefix(signature, "[T any]"))
		case "other name":
			decl = fmt.Sprintf("\nfunc %s%d%s { panic(0) }\n", rapid.SampledFrom([]string{"Sensitivityfee", "sensitivityFee", "TestSensitivity"}).Draw(t, "name"), i, signature)
		case "helper":
			decl = fmt.Sprintf("\nfunc helper%d() {}\n", i)
		case "test":
			decl = fmt.Sprintf("\nfunc Test%d(t *testing.T) {}\n", i)
			d.tests++
		case "fuzz":
			decl = fmt.Sprintf("\nfunc Fuzz%d(f *testing.F) {}\n", i)
			d.tests++
		}
		d.decls = append(d.decls, decl)
	}
	return d
}

func TestDeclarationSignatures(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		d := drawFile(t)
		src := "package p\n" + strings.Join(d.decls, "")
		f, err := parser.ParseFile(token.NewFileSet(), "", src, 0)
		if err != nil {
			t.Fatalf("%v in\n%s", err, src)
		}
		names, malformed := declarations(f.Decls)
		if !slices.Equal(names, d.names) || !slices.Equal(malformed, d.malformed) {
			t.Fatalf("declared %q and malformed %q, want %q and %q, in\n%s", names, malformed, d.names, d.malformed, src)
		}
		only := d.tests == 0 && len(d.names)+len(d.malformed) > 0
		if got := onlyDeclares("a/fee_sensitivity_test.go", []byte(src)); got != only {
			t.Fatalf("only declares = %v, want %v, in\n%s", got, only, src)
		}
		if onlyDeclares("a/fee_test.go", []byte(src)) {
			t.Fatalf("an ordinary test file is taken for a declaration:\n%s", src)
		}
	})
}

// A file with a syntax error is parsed once whole and once function by function, so a target can turn
// up twice. assure rejects a response that lists a target twice.
func TestDeclarationsAroundASyntaxError(t *testing.T) {
	errors := append([]string{"func SensitivityBad() (", "func SensitivityBad" + declares + " { ( }"}, syntaxErrors...)
	rapid.Check(t, func(t *rapid.T) {
		d := drawFile(t)
		at := rapid.IntRange(0, len(d.decls)).Draw(t, "error before")
		broken := slices.Insert(slices.Clone(d.decls), at, "\n"+rapid.SampledFrom(errors).Draw(t, "error")+"\n")
		src := "package p\n" + strings.Join(broken, "")
		_, decls := parseDecls([]byte(src))
		names, malformed := declarations(decls)
		if all := slices.Sorted(slices.Values(slices.Concat(names, malformed))); len(slices.Compact(slices.Clone(all))) != len(all) {
			t.Fatalf("declared %q and malformed %q; each target is listed once, in\n%s", names, malformed, src)
		}
		// Whether the broken function itself is listed is not specified.
		isBad := func(name string) bool { return name == "SensitivityBad" }
		names, malformed = slices.DeleteFunc(names, isBad), slices.DeleteFunc(malformed, isBad)
		slices.Sort(names)
		slices.Sort(malformed)
		if !slices.Equal(names, slices.Sorted(slices.Values(d.names))) || !slices.Equal(malformed, slices.Sorted(slices.Values(d.malformed))) {
			t.Fatalf("declared %q and malformed %q, want %q and %q whichever side of the syntax error they are on, in\n%s", names, malformed, d.names, d.malformed, src)
		}
	})
}

// A fix moves the helper xs out of an existing declaration file, so the file's old version does not
// compile beside the fix's test files.
const movedHelper = "package a\n\nfunc xs() []int { return []int{1, 2, 3} }\n"

var (
	newDeclaration = "package a\n" + oneDay.source("SensitivityLast", "\t\treturn map[string]float64{\"last\": float64(Last(xs())) * p[\"days\"]}, nil")
	oldDeclaration = newDeclaration + strings.TrimPrefix(movedHelper, "package a\n")
)

func TestFailOnBaseLeavesOutDeclarations(t *testing.T) {
	const ordinary = "package b\n\nimport \"testing\"\n\nfunc TestNamedLikeADeclaration(t *testing.T) { t.Fatal(\"red\") }\n"
	dir := committedModule(t, map[string]string{"a/a.go": offByOne, "a/a_test.go": oldTest, "a/last_sensitivity_test.go": oldDeclaration, "b/b.go": "package b\n"})
	newAPI := oneDay.source("SensitivityCap", "\t\treturn map[string]float64{\"x\": Cap(p[\"days\"])}, nil")
	writeFiles(t, dir, map[string]string{
		"a/a.go":                     strings.Replace(offByOne, "len(xs)-2", "len(xs)-1", 1) + "\nfunc Cap(x float64) float64 { return min(x, 500) }\n",
		"a/a_test.go":                oldTest + "\nfunc TestBoundary(t *testing.T) {\n\tif Last([]int{1, 2, 3}) != 3 {\n\t\tt.Fatal(\"off by one\")\n\t}\n}\n",
		"a/cap_sensitivity_test.go":  "package a\n" + newAPI,
		"a/last_sensitivity_test.go": newDeclaration,
		"a/xs_test.go":               movedHelper,
		"b/b_sensitivity_test.go":    ordinary,
	})
	j, _ := baseRun(t, dir)
	var failed []string
	for _, c := range j.Failing {
		failed = append(failed, c.Name[strings.LastIndexByte(c.Name, '.')+1:])
	}
	slices.Sort(failed)
	if j.Cases != 2 || j.Failures != 2 || j.Errors != 0 || !slices.Equal(failed, []string{"TestBoundary", "TestNamedLikeADeclaration"}) {
		t.Fatalf("got %+v; the declaration calls Cap, which the base commit lacks, so with it the package of TestBoundary would not build. "+
			"The base version of last_sensitivity_test.go declares xs, which the fix moved to xs_test.go, so it must not stay either. "+
			"A file that holds tests is judged whatever its name", j)
	}
}

func TestDescribeAdvertisesSensitivity(t *testing.T) {
	if v, _ := invoke(t, "describe"); v["sensitivity"] != true {
		t.Fatalf("sensitivity = %v; without it, assure does not read this adapter's sensitivity targets", v["sensitivity"])
	}
}
