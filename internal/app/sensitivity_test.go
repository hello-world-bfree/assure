//go:build unix

package app

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/hello-world-bfree/assure/internal/adapterproto"
	"github.com/hello-world-bfree/assure/internal/core"
)

const scanFile = "p/fees_sensitivity.aa"

func scanned(name string, run, declared int) adapterproto.CampaignTarget {
	tg := ranTarget(name, scanFile)
	tg.Kind, tg.StepsRun, tg.StepsDeclared = "sensitivity", run, declared
	return tg
}

func measured(point, input, direction, base, value string) adapterproto.Measurement {
	return adapterproto.Measurement{
		Target: "fees", Path: scanFile, Point: point, Input: input, Step: "0.01", Direction: direction,
		Outputs: map[string]adapterproto.OutputChange{"fee": {Base: base, Value: value}},
	}
}

func crashedStep(point, input, direction, msg string) adapterproto.Measurement {
	return adapterproto.Measurement{Target: "fees", Path: scanFile, Point: point, Input: input, Step: "1", Direction: direction, Error: msg}
}

// scanOf is a campaign whose only target, fees, ran these steps of the declared number.
func scanOf(declared int, ms ...adapterproto.Measurement) adapterproto.Campaign {
	c := quietCampaign("aa")
	c.Targets = []adapterproto.CampaignTarget{scanned("fees", len(ms), declared)}
	c.Measurements = ms
	return c
}

type scanT interface {
	fataler
	Context() context.Context
}

// scan runs the campaign and returns the findings that findings() has checked against the schema.
func (f fuzzFixture) scan(t scanT, c adapterproto.Campaign, expected ...core.ExpectedChange) ([]AuditFinding, []core.ExpectedChange) {
	t.Helper()
	f.install(t, "aa", "", c)
	req := request(time.Hour, "aa")
	req.Expected = expected
	res, err := Fuzz(t.Context(), f.m, req)
	if err != nil {
		t.Fatalf("Fuzz: %v", err)
	}
	return f.findings(t).Findings, res.Stale
}

func drawMeasurements(t *rapid.T, targets []string) []adapterproto.Measurement {
	number := rapid.SampledFrom([]string{"0", "100", "100.00", "1e2", "-250.10", "12345678901234567890.123456789", "0.1"})
	var out []adapterproto.Measurement
	for _, target := range targets {
		for _, point := range []string{"at_cap", "month end"} {
			for _, input := range []string{"amount", "days"} {
				for _, direction := range []string{"up", "down"} {
					m := adapterproto.Measurement{
						Target: target, Path: scanFile, Point: point, Input: input, Direction: direction,
						Step: rapid.SampledFrom([]string{"0.010", "1", "1e-3"}).Draw(t, "step"),
					}
					if rapid.IntRange(0, 4).Draw(t, "fails") == 0 {
						m.Error = rapid.SampledFrom([]string{"division by zero", "no output \"fee\"\n\tin <run>"}).Draw(t, "error")
					} else {
						m.Outputs = map[string]adapterproto.OutputChange{}
						for _, o := range []string{"fee", "balance"}[:rapid.IntRange(1, 2).Draw(t, "outputs")] {
							m.Outputs[o] = adapterproto.OutputChange{Base: number.Draw(t, "base"), Value: number.Draw(t, "value")}
						}
					}
					out = append(out, m)
				}
			}
		}
	}
	return out
}

func changedOutput(t fataler, o adapterproto.OutputChange) bool {
	t.Helper()
	base, err1 := strconv.ParseFloat(o.Base, 64)
	value, err2 := strconv.ParseFloat(o.Value, 64)
	if err1 != nil || err2 != nil {
		t.Fatalf("%+v: %v %v", o, err1, err2)
	}
	return base != value
}

func checkSensitivityFinding(t *rapid.T, got AuditFinding, ms []adapterproto.Measurement) {
	s := got.Sensitivity
	if got.Kind != "sensitivity" || got.Language != "aa" || s == nil {
		t.Fatalf("finding %+v, want a sensitivity finding", got)
	}
	i := slices.IndexFunc(ms, func(m adapterproto.Measurement) bool {
		return m.Target == got.Target && m.Path == got.Path && m.Point == s.Point && m.Input == s.Input && m.Direction == s.Direction
	})
	if i < 0 {
		t.Fatalf("finding %+v %+v names no step that ran", got, s)
	}
	m := ms[i]
	named := []string{s.Point, s.Input, s.Step}
	if m.Error != "" {
		named = append(named, m.Error)
	} else {
		named = append(named, s.Output, s.Base, s.Value)
	}
	if s.Step != m.Step || s.Error != m.Error || (adapterproto.OutputChange{Base: s.Base, Value: s.Value}) != m.Outputs[s.Output] {
		t.Fatalf("finding holds %+v, but the target reported %+v", s, m)
	}
	for _, part := range named {
		if !strings.Contains(got.Detail, part) {
			t.Fatalf("detail %q lacks %q", got.Detail, part)
		}
	}
}

func TestFuzzReportsFailedStepsAndTheLargestChangesAsMeasured(t *testing.T) {
	f := newFuzzFixture(t, "")
	rapid.Check(t, func(rt *rapid.T) {
		targets := []string{"fees", "tax"}[:rapid.IntRange(1, 2).Draw(rt, "targets")]
		ms := drawMeasurements(rt, targets)
		c := quietCampaign("aa")
		for _, name := range targets {
			c.Targets = append(c.Targets, scanned(name, len(ms)/len(targets), len(ms)/len(targets)))
		}
		c.Measurements = ms
		got, _ := f.scan(rt, c)

		want := map[string]int{}
		for _, m := range ms {
			if m.Error != "" {
				want[m.Target+" fails"]++
			}
			for name, o := range m.Outputs {
				if k := m.Target + " " + name; changedOutput(rt, o) {
					want[k] = min(3, want[k]+1)
				}
			}
		}
		count := map[string]int{}
		for _, a := range got {
			checkSensitivityFinding(rt, a, ms)
			if a.Sensitivity.Error != "" {
				count[a.Target+" fails"]++
			} else {
				count[a.Target+" "+a.Sensitivity.Output]++
			}
		}
		if !maps.Equal(count, want) {
			rt.Fatalf("findings per output %v, want %v", count, want)
		}
		checkUniqueIDs(rt, got)
	})
}

func TestFuzzSensitivityFindingHoldsTheSizeAndTheMedian(t *testing.T) {
	f := newFuzzFixture(t, "")
	got, _ := f.scan(t, scanOf(3,
		measured("at_cap", "amount", "up", "1000", "600"),
		measured("at_cap", "amount", "down", "1000", "999"),
		measured("at_cap", "days", "up", "1000", "999"),
	))
	i := slices.IndexFunc(got, func(a AuditFinding) bool { return a.Sensitivity.Value == "600" })
	if i < 0 || got[i].Sensitivity.Change != 0.4 || got[i].Sensitivity.MedianChange != 0.001 {
		t.Fatalf("findings %+v, want one with a change of 0.4 beside a median of 0.001", got)
	}
	for _, n := range []string{"0.4", "0.001"} {
		if !strings.Contains(got[i].Detail, n) {
			t.Errorf("detail %q lacks %s", got[i].Detail, n)
		}
	}
}

func TestFuzzSensitivityFindingIDNamesTheChangeNotItsValues(t *testing.T) {
	f := newFuzzFixture(t, "")
	base := func() adapterproto.Campaign { return scanOf(9, measured("at_cap", "amount", "up", "100", "50")) }
	id := func(value string, c adapterproto.Campaign) string {
		t.Helper()
		got, _ := f.scan(t, c)
		for _, a := range got {
			if a.Sensitivity.Value == value {
				return a.ID
			}
		}
		t.Fatalf("no finding with value %s in %+v", value, got)
		return ""
	}
	first := id("50", base())
	same := map[string]func(*adapterproto.Campaign) string{
		"other values": func(c *adapterproto.Campaign) string {
			c.Measurements[0].Outputs["fee"] = adapterproto.OutputChange{Base: "80", Value: "10"}
			return "10"
		},
		"another step beside it": func(c *adapterproto.Campaign) string {
			*c = scanOf(9, measured("at_cap", "amount", "down", "100", "1"), c.Measurements[0])
			return "50"
		},
	}
	for name, change := range same {
		c := base()
		value := change(&c)
		if got := id(value, c); got != first {
			t.Errorf("%s: ID %s, want %s as before", name, got, first)
		}
	}
	ids := map[string]string{first: "the first finding"}
	other := map[string]func(*adapterproto.Campaign){
		"target": func(c *adapterproto.Campaign) { c.Targets[0].Name, c.Measurements[0].Target = "tax", "tax" },
		"file": func(c *adapterproto.Campaign) {
			c.Targets[0].Path, c.Measurements[0].Path = "p/b_sensitivity.aa", "p/b_sensitivity.aa"
		},
		"point":     func(c *adapterproto.Campaign) { c.Measurements[0].Point = "month_end" },
		"input":     func(c *adapterproto.Campaign) { c.Measurements[0].Input = "days" },
		"direction": func(c *adapterproto.Campaign) { c.Measurements[0].Direction = "down" },
		"output": func(c *adapterproto.Campaign) {
			c.Measurements[0].Outputs = map[string]adapterproto.OutputChange{"balance": c.Measurements[0].Outputs["fee"]}
		},
	}
	for name, change := range other {
		c := base()
		change(&c)
		got := id("50", c)
		if prev, dup := ids[got]; dup {
			t.Errorf("another %s has the ID of %s", name, prev)
		}
		ids[got] = "another " + name
	}
}

func expectedStep(point, input, direction string) core.ExpectedChange {
	return core.ExpectedChange{
		StepID: core.StepID{ScanTarget: core.ScanTarget{Path: scanFile, Target: "fees"}, Point: point, Input: input, Direction: direction},
		Fails:  true, Rationale: "a rule that a human knows", Approver: "owner",
	}
}

func expectedFee(point, input, direction string, most float64) core.ExpectedChange {
	e := expectedStep(point, input, direction)
	e.Fails, e.Output, e.MaxChange = false, "fee", most
	return e
}

func TestFuzzLeavesOutExpectedChangesAndNamesStaleOnes(t *testing.T) {
	f := newFuzzFixture(t, "")
	steps := []adapterproto.Measurement{
		measured("month_close", "amount", "up", "100", "85"),
		measured("month_close", "rate", "up", "100", "40"),
		measured("month_close", "rate", "down", "100", "100"),
		crashedStep("month_close", "days", "down", "division by zero"),
	}
	covered := expectedFee("month_close", "amount", "up", 0.2)
	outgrown := expectedFee("month_close", "rate", "up", 0.2)
	failure := expectedStep("month_close", "days", "down")
	renamed := expectedFee("month_end", "amount", "up", 0.2)
	unchanged := expectedFee("month_close", "rate", "down", 0.2)
	recovered := expectedStep("month_close", "amount", "up")
	otherTarget := covered
	otherTarget.Target = "tax"
	all := []core.ExpectedChange{covered, outgrown, failure, renamed, unchanged, recovered, otherTarget}

	got, stale := f.scan(t, scanOf(len(steps), steps...), all...)
	if len(got) != 1 || got[0].Sensitivity.Value != "40" {
		t.Errorf("findings %+v, want only the change that outgrew its entry", got)
	}
	if want := []core.ExpectedChange{renamed, unchanged, recovered}; !slices.Equal(stale, want) {
		t.Errorf("stale entries %+v\nwant %+v", stale, want)
	}

	if _, stale := f.scan(t, scanOf(len(steps)+1, steps...), all...); len(stale) != 0 {
		t.Errorf("a scan that was cut off names stale entries %+v", stale)
	}
	for _, status := range []string{"failing", "not-run"} {
		c := quietCampaign("aa")
		c.Targets = []adapterproto.CampaignTarget{{Name: "fees", Path: scanFile, FoundBy: "name", Kind: "sensitivity", Status: status, Reason: "month_end: no rate"}}
		if _, stale := f.scan(t, c, all...); len(stale) != 0 {
			t.Errorf("a target that is %s names stale entries %+v", status, stale)
		}
	}
}

func TestFuzzReportsAFailingBasePointAsTestsFailing(t *testing.T) {
	f := newFuzzFixture(t, "")
	c := quietCampaign("aa")
	c.Targets = []adapterproto.CampaignTarget{{Name: "fees", Path: scanFile, FoundBy: "coverage", Kind: "sensitivity", Status: "failing", Reason: "month_end: KeyError: rate"}}
	got, _ := f.scan(t, c)
	if len(got) != 1 || got[0].Kind != "tests-failing" {
		t.Fatalf("findings %+v, want one of kind tests-failing", got)
	}
	for _, part := range []string{"fees in " + scanFile, "base point", "month_end: KeyError: rate"} {
		if !strings.Contains(got[0].Detail, part) {
			t.Errorf("detail %q lacks %q", got[0].Detail, part)
		}
	}
	for _, part := range []string{"seed", "fuzzed"} {
		if strings.Contains(got[0].Detail, part) {
			t.Errorf("detail %q speaks of %q, which a sensitivity target has nothing to do with", got[0].Detail, part)
		}
	}
}

func TestFuzzRecordsTheStepCountsOfACutOffScan(t *testing.T) {
	f := newFuzzFixture(t, "")
	var ms []adapterproto.Measurement
	for i := range 150 {
		ms = append(ms, measured("p", fmt.Sprintf("input%d", i), "up", "1000", strconv.Itoa(1000+i)))
	}
	got, _ := f.scan(t, scanOf(400, ms...))
	var values []string
	for _, a := range got {
		values = append(values, a.Sensitivity.Value)
	}
	slices.Sort(values)
	if !slices.Equal(values, []string{"1147", "1148", "1149"}) {
		t.Errorf("reported values %v, want the three largest of the 150 steps that ran", values)
	}
	tg := f.findings(t).Campaign.Targets["aa"][0]
	if tg.Kind != "sensitivity" || tg.StepsRun != 150 || tg.StepsDeclared != 400 {
		t.Errorf("the target's entry is %+v, want 150 of 400 steps", tg)
	}
}
