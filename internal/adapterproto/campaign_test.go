//go:build unix

package adapterproto

import (
	"errors"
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
)

const emptyCampaign = `{"protocol":1,"targets":[],"crashers":[],"measurements":[],"tool_versions":{"go":"go1.27.5"},"pinned_by":{}}`

var campaignReq = CampaignRequest{Scope: "scope.json", Budget: time.Second, Seed: 1, Out: "out", Crashers: "crashers"}

func TestRunCampaignPassesArgumentsExactly(t *testing.T) {
	fakeAdapter(t, "go", `printf '%s\0' "$@" > args; echo '`+emptyCampaign+`'`)
	base := t.TempDir()
	arg := rapid.OneOf(
		rapid.StringMatching(`[a-z./]{1,12}`),
		rapid.StringMatching(`[-a-z '"$*;\\\n]{1,12}`),
	)
	rapid.Check(t, func(rt *rapid.T) {
		dir, err := os.MkdirTemp(base, "case")
		if err != nil {
			rt.Fatal(err)
		}
		req := CampaignRequest{
			Scope:         arg.Draw(rt, "scope"),
			Budget:        time.Duration(rapid.Int64Range(1, int64(24*time.Hour)).Draw(rt, "budget")),
			Seed:          rapid.OneOf(rapid.Uint64(), rapid.SampledFrom([]uint64{0, math.MaxUint64})).Draw(rt, "seed"),
			Out:           arg.Draw(rt, "out"),
			Crashers:      arg.Draw(rt, "crashers"),
			CoverageCache: rapid.OneOf(rapid.Just(""), arg).Draw(rt, "coverage cache"),
		}
		if _, err := RunCampaign(t.Context(), dir, "go", req); err != nil {
			rt.Fatalf("RunCampaign: %v", err)
		}
		data, err := os.ReadFile(filepath.Join(dir, "args"))
		if err != nil {
			rt.Fatalf("the adapter did not run in the given directory: %v", err)
		}
		got := strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
		want := []string{"campaign", "--scope", req.Scope, "--budget", "", "--seed", strconv.FormatUint(req.Seed, 10), "--out", req.Out, "--crashers", req.Crashers}
		if req.CoverageCache != "" {
			want = append(want, "--coverage-cache", req.CoverageCache)
		}
		if len(got) == len(want) {
			if d, err := time.ParseDuration(got[4]); err != nil || d != req.Budget {
				rt.Fatalf("--budget %q parses as %s, %v; want %s", got[4], d, err, req.Budget)
			}
			want[4] = got[4]
		}
		if !slices.Equal(got, want) {
			rt.Fatalf("adapter received %q, want %q", got, want)
		}
	})
}

func campaignBody(c Campaign) map[string]any {
	targets := []any{}
	for _, tg := range c.Targets {
		m := map[string]any{"name": tg.Name, "path": tg.Path, "found_by": tg.FoundBy, "status": tg.Status, "seconds": tg.Seconds, "runs": tg.Runs}
		if tg.Reason != "" {
			m["reason"] = tg.Reason
		}
		if tg.Inputs != nil {
			m["inputs"] = *tg.Inputs
		}
		if tg.Kind != "" {
			m["kind"] = tg.Kind
			if tg.Status == "ran" {
				m["steps_run"], m["steps_declared"] = tg.StepsRun, tg.StepsDeclared
			}
		}
		targets = append(targets, m)
	}
	crashers := []any{}
	for _, cr := range c.Crashers {
		m := map[string]any{"target": cr.Target, "path": cr.Path, "counterexample": cr.Counterexample, "reproduce": cr.Reproduce, "reproduced": cr.Reproduced}
		for k, v := range map[string]string{"seed": cr.Seed, "file": cr.File, "note": cr.Note} {
			if v != "" {
				m[k] = v
			}
		}
		crashers = append(crashers, m)
	}
	measurements := []any{}
	for _, s := range c.Measurements {
		m := map[string]any{"target": s.Target, "path": s.Path, "point": s.Point, "input": s.Input, "step": s.Step, "direction": s.Direction}
		if s.Error != "" {
			m["error"] = s.Error
		}
		if s.Outputs != nil {
			outputs := map[string]any{}
			for name, o := range s.Outputs {
				outputs[name] = map[string]any{"base": o.Base, "value": o.Value}
			}
			m["outputs"] = outputs
		}
		measurements = append(measurements, m)
	}
	body := map[string]any{"protocol": 1, "targets": targets, "crashers": crashers, "measurements": measurements, "tool_versions": c.ToolVersions, "pinned_by": c.PinnedBy}
	if c.Untracked != nil {
		body["untracked"] = c.Untracked
	}
	if c.Environment != nil {
		body["environment"] = map[string]any{"message": c.Environment.Message}
	}
	return body
}

var targetGen = rapid.Custom(func(t *rapid.T) CampaignTarget {
	tg := CampaignTarget{
		Name:    rapid.SampledFrom([]string{"FuzzDecode", "TestRoundTrip", "FuzzEncode"}).Draw(t, "name"),
		Path:    rapid.SampledFrom([]string{"a/x_test.go", "b/x_test.go"}).Draw(t, "path"),
		FoundBy: rapid.SampledFrom([]string{"coverage", "name"}).Draw(t, "found_by"),
		Status:  rapid.SampledFrom([]string{"ran", "failing", "not-run"}).Draw(t, "status"),
		Seconds: rapid.Float64Range(0, 600).Draw(t, "seconds"),
	}
	if tg.Status != "ran" {
		tg.Reason = rapid.StringMatching(`[a-z ]{1,20}`).Draw(t, "reason")
		return tg
	}
	tg.Runs = rapid.IntRange(1, 500).Draw(t, "runs")
	if rapid.Bool().Draw(t, "counts inputs") {
		n := rapid.OneOf(rapid.Just(int64(0)), rapid.Int64Range(1, 1<<60)).Draw(t, "inputs")
		tg.Inputs = &n
	}
	return tg
})

func crasherFor(t *rapid.T, tg CampaignTarget) Crasher {
	return Crasher{
		Target:         tg.Name,
		Path:           tg.Path,
		Counterexample: rapid.StringMatching(`[ -~\n]{1,30}`).Draw(t, "counterexample"),
		Reproduce:      rapid.StringMatching(`[ -~]{1,30}`).Draw(t, "reproduce"),
		Reproduced:     rapid.Bool().Draw(t, "reproduced"),
		Seed:           rapid.SampledFrom([]string{"", "0", "18446744073709551615"}).Draw(t, "seed"),
		File:           rapid.SampledFrom([]string{"", "0a1b/771e938e"}).Draw(t, "file"),
		Note:           rapid.SampledFrom([]string{"", "did not recur"}).Draw(t, "note"),
	}
}

// finiteNumber mixes in text a float64 would change, and exponents at and below its range.
var finiteNumber = rapid.OneOf(
	rapid.StringMatching(`-?(0|[1-9][0-9]{0,30})(\.[0-9]{1,20})?([eE][+-]?[0-9]{1,2})?`),
	rapid.SampledFrom([]string{"0", "-0.00", "1.7976931348623157e308", "-1.7976931348623157E+308", "1e-400"}),
)

var positiveNumber = rapid.OneOf(
	rapid.StringMatching(`[1-9][0-9]{0,20}(\.[0-9]{1,20})?([eE][+-]?[0-9]{1,2})?`),
	rapid.StringMatching(`0\.[0-9]{0,10}[1-9]`),
)

var overflowingNumber = rapid.SampledFrom([]string{"1e400", "-1e400", "1.8e308", "9E+999999999999", "1" + strings.Repeat("0", 400)})

func measurementFor(t *rapid.T, tg CampaignTarget, point, input, direction string) Measurement {
	m := Measurement{Target: tg.Name, Path: tg.Path, Point: point, Input: input, Step: positiveNumber.Draw(t, "step"), Direction: direction}
	if rapid.Bool().Draw(t, "step failed") {
		m.Error = "division by zero"
		return m
	}
	m.Outputs = map[string]OutputChange{}
	for _, name := range rapid.SliceOfNDistinct(rapid.SampledFrom([]string{"fee", "balance", "days"}), 1, 3, rapid.ID[string]).Draw(t, "outputs") {
		m.Outputs[name] = OutputChange{Base: finiteNumber.Draw(t, "base"), Value: finiteNumber.Draw(t, "value")}
	}
	return m
}

var (
	stepPoints     = []string{"month_end", "at_cap"}
	stepInputs     = []string{"rate", "days"}
	stepDirections = []string{"up", "down"}
)

// measured turns tg into a sensitivity target that ran, with some of the steps these names allow.
func measured(t *rapid.T, tg CampaignTarget) (CampaignTarget, []Measurement) {
	var all []Measurement
	for _, point := range stepPoints {
		for _, input := range stepInputs {
			for _, direction := range stepDirections {
				all = append(all, measurementFor(t, tg, point, input, direction))
			}
		}
	}
	ms := rapid.Permutation(all).Draw(t, "steps")[:rapid.IntRange(1, len(all)).Draw(t, "steps run")]
	tg.Status, tg.Reason, tg.Runs, tg.Inputs, tg.Kind = "ran", "", 1, nil, "sensitivity"
	tg.StepsRun = len(ms)
	tg.StepsDeclared = len(ms) + rapid.IntRange(0, 5).Draw(t, "steps left")
	return tg, ms
}

func targetKey(t CampaignTarget) string { return t.Path + " " + t.Name }

var campaignCase = rapid.Custom(func(t *rapid.T) Campaign {
	c := Campaign{
		Targets:      rapid.SliceOfNDistinct(targetGen, 0, 6, targetKey).Draw(t, "targets"),
		Crashers:     []Crasher{},
		Measurements: []Measurement{},
		ToolVersions: map[string]string{"go": "go1.27.5"},
		PinnedBy:     map[string]string{},
	}
	for i, tg := range c.Targets {
		if rapid.Bool().Draw(t, "sensitivity target") {
			if tg.Status != "ran" {
				c.Targets[i].Kind = "sensitivity"
				continue
			}
			var ms []Measurement
			c.Targets[i], ms = measured(t, tg)
			c.Measurements = append(c.Measurements, ms...)
			continue
		}
		if tg.Status == "ran" && rapid.Bool().Draw(t, "crashes") {
			c.Crashers = append(c.Crashers, crasherFor(t, tg))
		}
	}
	if len(c.Measurements) > 0 {
		c.Measurements = rapid.Permutation(c.Measurements).Draw(t, "measurement order")
	}
	if rapid.Bool().Draw(t, "pinned") {
		c.PinnedBy["go"] = "mise.local.toml"
		if rapid.Bool().Draw(t, "untracked") {
			c.Untracked = []string{"go"}
		}
	}
	return c
})

func respondCampaign(rt *rapid.T, resp, dir string, c Campaign) (Campaign, error) {
	writeResponse(rt, resp, campaignBody(c))
	return runCampaign(rt.Context(), dir, "go", campaignReq, time.Minute)
}

func TestRunCampaignDecodesTheResponse(t *testing.T) {
	resp := respondingAdapter(t, "")
	dir := t.TempDir()
	rapid.Check(t, func(rt *rapid.T) {
		want := campaignCase.Draw(rt, "campaign")
		if rapid.Bool().Draw(rt, "environment") {
			want = Campaign{Targets: []CampaignTarget{}, Crashers: []Crasher{}, Measurements: []Measurement{}, ToolVersions: map[string]string{}, PinnedBy: map[string]string{}, Environment: &Environment{Message: "go is not on PATH"}}
		}
		got, err := respondCampaign(rt, resp, dir, want)
		if err != nil {
			rt.Fatalf("valid response rejected: %v", err)
		}
		if !reflect.DeepEqual(got, want) {
			rt.Fatalf("decoded %+v, want %+v", got, want)
		}
	})
}

func TestRunCampaignRejectsInconsistentResponses(t *testing.T) {
	resp := respondingAdapter(t, "")
	dir := t.TempDir()
	ran := CampaignTarget{Name: "FuzzBad", Path: "a/x_test.go", FoundBy: "coverage", Status: "ran", Runs: 1}
	scan := CampaignTarget{Name: "fees_sensitivity", Path: "a/fees_sensitivity.py", FoundBy: "name"}
	// A wrong step count is also refused, so naming the target would not show that this rule caught it.
	const notScanned = `"fees_sensitivity" in a/fees_sensitivity.py is not a sensitivity target that ran`
	// scanned adds a consistent scan, then lets spoil break one thing about it.
	scanned := func(spoil func(rt *rapid.T, tg *CampaignTarget, ms []Measurement) []Measurement) func(*rapid.T, *Campaign) {
		return func(rt *rapid.T, c *Campaign) {
			tg, ms := measured(rt, scan)
			ms = spoil(rt, &tg, ms)
			c.Targets, c.Measurements = append(c.Targets, tg), append(c.Measurements, ms...)
		}
	}
	overflowing := func(set func(m *Measurement, n string)) func(*rapid.T, *Campaign) {
		return scanned(func(rt *rapid.T, _ *CampaignTarget, ms []Measurement) []Measurement {
			set(&ms[rapid.IntRange(0, len(ms)-1).Draw(rt, "overflowing step")], overflowingNumber.Draw(rt, "number"))
			return ms
		})
	}
	defects := map[string]struct {
		names string
		add   func(rt *rapid.T, c *Campaign)
	}{
		"duplicate target": {ran.Name, func(rt *rapid.T, c *Campaign) {
			again := ran
			if rapid.Bool().Draw(rt, "second is not-run") {
				again.Status, again.Reason, again.Runs = "not-run", "no share left", 0
			}
			c.Targets = append(c.Targets, rapid.Permutation([]CampaignTarget{ran, again}).Draw(rt, "duplicates")...)
		}},
		"crasher for a target that did not run": {ran.Name, func(rt *rapid.T, c *Campaign) {
			idle := ran
			idle.Status, idle.Reason, idle.Runs = rapid.SampledFrom([]string{"failing", "not-run"}).Draw(rt, "idle status"), "r", 0
			c.Targets = append(c.Targets, idle)
			c.Crashers = append(c.Crashers, crasherFor(rt, idle))
		}},
		"crasher for an unlisted target": {ran.Name, func(rt *rapid.T, c *Campaign) {
			if rapid.Bool().Draw(rt, "same name ran in another file") {
				other := ran
				other.Path = "b/x_test.go"
				c.Targets = append(c.Targets, other)
			}
			c.Crashers = append(c.Crashers, crasherFor(rt, ran))
		}},
		"second crasher for one target": {ran.Name, func(rt *rapid.T, c *Campaign) {
			c.Targets = append(c.Targets, ran)
			c.Crashers = append(c.Crashers, crasherFor(rt, ran), crasherFor(rt, ran))
		}},
		"measurement for a target that did not run": {notScanned, scanned(func(rt *rapid.T, tg *CampaignTarget, ms []Measurement) []Measurement {
			tg.Status, tg.Reason, tg.Runs = rapid.SampledFrom([]string{"failing", "not-run"}).Draw(rt, "idle status"), "r", 0
			tg.StepsRun, tg.StepsDeclared = 0, 0
			return ms
		})},
		"measurement for a target that is not a sensitivity target": {notScanned, scanned(func(_ *rapid.T, tg *CampaignTarget, ms []Measurement) []Measurement {
			tg.Kind, tg.StepsRun, tg.StepsDeclared = "", 0, 0
			return ms
		})},
		"measurement for an unlisted target": {notScanned, func(rt *rapid.T, c *Campaign) {
			if rapid.Bool().Draw(rt, "same name ran in another file") {
				other := scan
				other.Path = "b/fees_sensitivity.py"
				other, ms := measured(rt, other)
				c.Targets, c.Measurements = append(c.Targets, other), append(c.Measurements, ms...)
			}
			c.Measurements = append(c.Measurements, measurementFor(rt, scan, "at_cap", "rate", "up"))
		}},
		"duplicate step": {scan.Name, scanned(func(rt *rapid.T, tg *CampaignTarget, ms []Measurement) []Measurement {
			m := rapid.SampledFrom(ms).Draw(rt, "repeated")
			tg.StepsRun++
			tg.StepsDeclared++
			return append(ms, measurementFor(rt, *tg, m.Point, m.Input, m.Direction))
		})},
		"step overflows float64": {scan.Name, overflowing(func(m *Measurement, n string) { m.Step = strings.TrimPrefix(n, "-") })},
		"base overflows float64": {scan.Name, overflowing(func(m *Measurement, n string) {
			m.Error, m.Outputs = "", map[string]OutputChange{"fee": {Base: "1", Value: "2"}, "tax": {Base: n, Value: "2"}}
		})},
		"value overflows float64": {scan.Name, overflowing(func(m *Measurement, n string) {
			m.Error, m.Outputs = "", map[string]OutputChange{"fee": {Base: "1", Value: "2"}, "tax": {Base: "1", Value: n}}
		})},
		"steps_run above the measurements": {scan.Name, scanned(func(rt *rapid.T, tg *CampaignTarget, ms []Measurement) []Measurement {
			tg.StepsRun += rapid.IntRange(1, 3).Draw(rt, "unmeasured")
			tg.StepsDeclared = tg.StepsRun + rapid.IntRange(0, 3).Draw(rt, "left")
			return ms[:rapid.IntRange(0, len(ms)).Draw(rt, "kept")]
		})},
		"steps_run below the measurements": {scan.Name, scanned(func(rt *rapid.T, tg *CampaignTarget, ms []Measurement) []Measurement {
			tg.StepsRun = rapid.IntRange(1, 3).Draw(rt, "steps_run")
			for len(ms) <= tg.StepsRun {
				ms = append(ms, measurementFor(rt, *tg, "extra", strconv.Itoa(len(ms)), "up"))
			}
			tg.StepsDeclared = len(ms)
			return ms
		})},
		"steps_run above steps_declared": {scan.Name, scanned(func(rt *rapid.T, tg *CampaignTarget, ms []Measurement) []Measurement {
			ms = append(ms, measurementFor(rt, *tg, "extra", "days", "up"))
			tg.StepsRun, tg.StepsDeclared = len(ms), rapid.IntRange(1, len(ms)-1).Draw(rt, "steps_declared")
			return ms
		})},
		"pin without a version": {"gremlins", func(_ *rapid.T, c *Campaign) { c.PinnedBy["gremlins"] = "default" }},
		"untracked without a pin": {"gremlins", func(_ *rapid.T, c *Campaign) {
			c.ToolVersions["gremlins"] = "0.6.0"
			c.Untracked = append(c.Untracked, "gremlins")
		}},
	}
	for _, name := range slices.Sorted(maps.Keys(defects)) {
		t.Run(name, func(t *testing.T) {
			rapid.Check(t, func(rt *rapid.T) {
				c := campaignCase.Draw(rt, "campaign")
				defects[name].add(rt, &c)
				got, err := respondCampaign(rt, resp, dir, c)
				ae, ok := errors.AsType[*Error](err)
				if !ok || ae.Adapter != "assure-adapter-go" || ae.Sub != "campaign" || !strings.Contains(err.Error(), defects[name].names) {
					rt.Fatalf("got %+v, %v; want a rejection from assure-adapter-go campaign naming %s", got, err, defects[name].names)
				}
			})
		})
	}
}

func TestOldCampaignProtocolIsRejectedNamingBothNumbers(t *testing.T) {
	old := `{"protocol":0,"targets":[],"crashers":[],"tool_versions":{"go":"go1.27.5"},"pinned_by":{}}`
	fakeAdapter(t, "go", `echo '`+old+`'`)
	c, err := RunCampaign(t.Context(), t.TempDir(), "go", campaignReq)
	ae, ok := errors.AsType[*Error](err)
	if !ok || ae.Adapter != "assure-adapter-go" || ae.Sub != "campaign" {
		t.Fatalf("got %+v, %v; a protocol-0 campaign comes from an adapter of an earlier release, so it must be refused naming assure-adapter-go campaign", c, err)
	}
	for _, want := range []string{"received protocol 0", "expected 1", "same release"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q; the user must learn that assure and the adapter are from different releases", err, want)
		}
	}
}

func TestRunCampaignFailuresNameTheAdapter(t *testing.T) {
	cases := map[string]struct{ script, want string }{
		"non-zero exit":    {"echo adapter-broke >&2; exit 1", "adapter-broke"},
		"invalid response": {`echo '{"protocol":1,"targets":[]}'`, "violates the protocol"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			fakeAdapter(t, "go", c.script)
			_, err := runCampaign(t.Context(), t.TempDir(), "go", campaignReq, time.Minute)
			ae, ok := errors.AsType[*Error](err)
			if !ok || ae.Adapter != "assure-adapter-go" || ae.Sub != "campaign" || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v; want an error from assure-adapter-go campaign mentioning %q", err, c.want)
			}
		})
	}
}

// A negative budget brings the 60-second grace within a test's reach.
func TestRunCampaignKillsTheAdapterSixtySecondsAfterItsBudget(t *testing.T) {
	fakeAdapter(t, "go", "exec sleep 20")
	req := campaignReq
	req.Budget = -58 * time.Second
	start := time.Now()
	_, err := RunCampaign(t.Context(), t.TempDir(), "go", req)
	if took := time.Since(start); err == nil || took < 2*time.Second || took > 10*time.Second {
		t.Fatalf("a budget of %s ended after %s with %v; want a kill after 2s", req.Budget, took, err)
	}
}
