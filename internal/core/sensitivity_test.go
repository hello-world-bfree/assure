package core

import (
	"errors"
	"fmt"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/hello-world-bfree/assure/internal/decode"
	"github.com/hello-world-bfree/assure/schemas"
)

const (
	largestFloat = "1.7976931348623157e308"
	feesPath     = "src/fees_sensitivity.py"
	feesTarget   = "fees_sensitivity"
)

var outputText = rapid.OneOf(
	rapid.SampledFrom([]string{
		"0", "-0", "0.00", "1", "-1", "100", "1e2", "100.00", "200",
		largestFloat, "-" + largestFloat, "1e308", "-1e308", "5e-324", "-5e-324",
	}),
	rapid.Map(rapid.IntRange(-4, 4), strconv.Itoa),
	rapid.Map(rapid.Float64Range(-math.MaxFloat64, math.MaxFloat64), func(f float64) string { return strconv.FormatFloat(f, 'g', -1, 64) }),
)

// exactSize states the size rule in rational arithmetic, which neither rounds nor overflows.
func exactSize(t fataler, v OutputValues) float64 {
	t.Helper()
	rat := func(s string) *big.Rat {
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			t.Fatal(err)
		}
		return new(big.Rat).SetFloat64(f)
	}
	base, value := rat(v.Base), rat(v.Value)
	diff := new(big.Rat).Sub(value, base)
	if diff.Sign() == 0 {
		return 0
	}
	larger := base.Abs(base)
	if value.Abs(value).Cmp(larger) > 0 {
		larger = value
	}
	size, _ := diff.Quo(diff.Abs(diff), larger).Float64()
	return size
}

func stepOf(point, input, direction string, outputs map[string]OutputValues) SensitivityStep {
	return SensitivityStep{StepID: StepID{ScanTarget{feesPath, feesTarget}, point, input, direction}, Step: "1", Outputs: outputs}
}

func reportedSize(t fataler, v OutputValues) float64 {
	t.Helper()
	got := RankSensitivity([]SensitivityStep{stepOf("p", "amount", "up", map[string]OutputValues{"fee": v})}, nil)
	switch len(got) {
	case 0:
		return 0
	case 1:
		return got[0].Size
	}
	t.Fatal("one step reported as", got)
	return 0
}

func TestChangeSizeIsTheDifferenceOverTheLargerValue(t *testing.T) {
	for _, c := range []struct {
		base, value string
		want        float64
	}{{"100", "200", 0.5}, {"0", "7", 1}, {largestFloat, "-" + largestFloat, 2}} {
		if got := reportedSize(t, OutputValues{c.base, c.value}); got != c.want {
			t.Errorf("%s to %s has size %v, want %v", c.base, c.value, got, c.want)
		}
	}
	rapid.Check(t, func(t *rapid.T) {
		v := OutputValues{outputText.Draw(t, "base"), outputText.Draw(t, "value")}
		got, want := reportedSize(t, v), exactSize(t, v)
		if want == 0 {
			if got != 0 {
				t.Fatalf("%+v is no change, but is reported with size %v", v, got)
			}
			return
		}
		if !(got > 0 && got <= 2) || math.Abs(got-want) > 1e-15*want {
			t.Fatalf("%+v has size %v, want %v, in (0, 2]", v, got, want)
		}
		if swapped := reportedSize(t, OutputValues{v.Value, v.Base}); swapped != got {
			t.Fatalf("%+v has size %v, and %v with base and value swapped", v, got, swapped)
		}
	})
}

var (
	scanTargets = []ScanTarget{{feesPath, feesTarget}, {feesPath, "other"}, {"src/tax_sensitivity.py", feesTarget}}
	scanOutputs = []string{"balance", "fee"}
	// Sizes of these are correctly rounded quotients, so equal sizes tie exactly, as in exactSize.
	tyingText = rapid.SampledFrom([]string{"0", "1", "2", "3", "4", "-1", "-2", "1.0", largestFloat, "-" + largestFloat})
)

func drawScan(t *rapid.T) []SensitivityStep {
	var ids []StepID
	for _, target := range scanTargets[:rapid.IntRange(1, len(scanTargets)).Draw(t, "targets")] {
		for _, point := range []string{"at_cap", "month_end"} {
			for _, input := range []string{"amount", "days", "rate"} {
				ids = append(ids, StepID{target, point, input, "up"}, StepID{target, point, input, "down"})
			}
		}
	}
	ids = rapid.Permutation(ids).Draw(t, "declared order")
	steps := make([]SensitivityStep, rapid.IntRange(0, len(ids)).Draw(t, "steps run"))
	for i := range steps {
		s := SensitivityStep{StepID: ids[i], Step: strconv.Itoa(i + 1)}
		if rapid.IntRange(0, 5).Draw(t, "fails") == 0 {
			s.Error = fmt.Sprintf("error %d", i)
		} else {
			s.Outputs = map[string]OutputValues{}
			for _, o := range scanOutputs[:rapid.IntRange(1, 2).Draw(t, "outputs")] {
				s.Outputs[o] = OutputValues{tyingText.Draw(t, "base"), tyingText.Draw(t, "value")}
			}
		}
		steps[i] = s
	}
	return steps
}

// drawExpected mostly draws entries that match a step, with limits on both sides of its size. None is
// below the size by so little that the difference could be rounding.
func drawExpected(t *rapid.T, steps []SensitivityStep) []ExpectedChange {
	var out []ExpectedChange
	add := func(e ExpectedChange) {
		if !slices.ContainsFunc(out, func(o ExpectedChange) bool { return o.StepID == e.StepID && o.Output == e.Output }) {
			out = append(out, e)
		}
	}
	for _, s := range steps {
		if rapid.IntRange(0, 2).Draw(t, "expected") > 0 {
			continue
		}
		e := ExpectedChange{StepID: s.StepID}
		if rapid.IntRange(0, 9).Draw(t, "renamed") == 0 {
			e.Point = "month_close"
		}
		if rapid.IntRange(0, 9).Draw(t, "entry of the other kind") == 0 == (s.Error == "") {
			e.Fails = true
			add(e)
			continue
		}
		e.Output = rapid.SampledFrom(scanOutputs).Draw(t, "expected output")
		limits := []float64{0.1, 2}
		if size := sizeOf(t, s, e.Output); size > 0 {
			limits = append(limits, size, size*(1-1e-6), min(2, math.Nextafter(size, 3)))
		}
		e.MaxChange = rapid.SampledFrom(limits).Draw(t, "max change")
		add(e)
	}
	return out
}

func sizeOf(t fataler, s SensitivityStep, output string) float64 {
	v, ok := s.Outputs[output]
	if !ok {
		return 0
	}
	return exactSize(t, v)
}

func isExpected(expected []ExpectedChange, s SensitivityStep, output string, size float64) bool {
	return slices.ContainsFunc(expected, func(e ExpectedChange) bool {
		if e.StepID != s.StepID {
			return false
		}
		if s.Error != "" {
			return e.Fails
		}
		return !e.Fails && e.Output == output && size <= e.MaxChange
	})
}

// wantRanked picks the largest unexpected change, the first declared among equals, three times.
func wantRanked(t fataler, steps []SensitivityStep, expected []ExpectedChange, target ScanTarget, output string) []SensitivityChange {
	var sizes []float64
	var left []SensitivityChange
	for _, s := range steps {
		size := sizeOf(t, s, output)
		if s.ScanTarget != target || size == 0 {
			continue
		}
		sizes = append(sizes, size)
		if !isExpected(expected, s, output, size) {
			left = append(left, SensitivityChange{StepID: s.StepID, Step: s.Step, Output: output, OutputValues: s.Outputs[output], Size: size})
		}
	}
	slices.Sort(sizes)
	var out []SensitivityChange
	for len(out) < 3 && len(left) > 0 {
		best := 0
		for i, c := range left {
			if c.Size > left[best].Size {
				best = i
			}
		}
		c := left[best]
		c.Median = (sizes[(len(sizes)-1)/2] + sizes[len(sizes)/2]) / 2
		out = append(out, c)
		left = slices.Delete(left, best, best+1)
	}
	return out
}

func TestRankReportsTheThreeLargestUnexpectedChangesPerOutput(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		steps := drawScan(t)
		expected := drawExpected(t, steps)
		got := RankSensitivity(steps, expected)
		total := 0
		for _, target := range scanTargets {
			for _, output := range scanOutputs {
				want := wantRanked(t, steps, expected, target, output)
				total += len(want)
				var ranked []SensitivityChange
				for _, c := range got {
					if c.ScanTarget == target && c.Output == output {
						ranked = append(ranked, c)
					}
				}
				if !slices.Equal(ranked, want) {
					t.Fatalf("%v %s: reported\n%+v\nwant\n%+v\nsteps %+v\nexpected %+v", target, output, ranked, want, steps, expected)
				}
			}
		}
		for _, s := range steps {
			if s.Error == "" || isExpected(expected, s, "", 0) {
				continue
			}
			total++
			if want := (SensitivityChange{StepID: s.StepID, Step: s.Step, Error: s.Error}); !slices.Contains(got, want) {
				t.Fatalf("no failure %+v in %+v", want, got)
			}
		}
		if len(got) != total {
			t.Fatalf("%d changes and failures reported, want %d: %+v", len(got), total, got)
		}
	})
}

// scaled is n * 10^-places as decimal text.
func scaled(n int64, places int) string {
	return new(big.Rat).SetFrac(big.NewInt(n), new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(places)), nil)).FloatString(places)
}

func reportedWithLimit(t fataler, v OutputValues, limit string) bool {
	t.Helper()
	maxChange, err := strconv.ParseFloat(limit, 64)
	if err != nil {
		t.Fatal(err)
	}
	s := stepOf("p", "amount", "up", map[string]OutputValues{"fee": v})
	return len(RankSensitivity([]SensitivityStep{s}, []ExpectedChange{{StepID: s.StepID, Output: "fee", MaxChange: maxChange}})) > 0
}

func TestLimitEqualToTheDecimalSizeCoversTheChange(t *testing.T) {
	for _, c := range []struct {
		OutputValues
		limit string
	}{
		{OutputValues{"0.08", "0.10"}, "0.2"},
		// The float64 difference is off by far more, relative to the limit, than in the other case.
		{OutputValues{"99999999.99", "100000000.00"}, "0.0000000001"},
	} {
		if reportedWithLimit(t, c.OutputValues, c.limit) {
			t.Fatalf("%+v is reported, but its size is the limit, %s", c.OutputValues, c.limit)
		}
	}
	rapid.Check(t, func(t *rapid.T) {
		// The smaller value is the larger one times 1 - size, so the size is exact in decimal.
		thousandths := rapid.Int64Range(1, 2000).Draw(t, "size in thousandths")
		cents := rapid.Int64Range(1, 1e9).Draw(t, "larger value in cents")
		if rapid.Bool().Draw(t, "negative") {
			cents = -cents
		}
		v := OutputValues{scaled(cents, 2), scaled(cents*(1000-thousandths), 5)}
		if rapid.Bool().Draw(t, "swapped") {
			v.Base, v.Value = v.Value, v.Base
		}
		if limit := scaled(thousandths, 3); reportedWithLimit(t, v, limit) {
			t.Fatalf("%+v is reported, but its size is the limit, %s", v, limit)
		}
		if limit := scaled(thousandths*1000-1, 6); !reportedWithLimit(t, v, limit) {
			t.Fatalf("%+v is not reported, but its size, %s, is over the limit, %s", v, scaled(thousandths, 3), limit)
		}
	})
}

func TestStaleEntriesAreThoseACompletedScanDidNotProduce(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		steps := drawScan(t)
		expected := drawExpected(t, steps)
		completed := map[ScanTarget]bool{}
		for _, target := range scanTargets {
			if rapid.IntRange(0, 3).Draw(t, "completed") > 0 {
				completed[target] = true
			}
		}
		got := StaleExpected(steps, expected, completed)
		n := 0
		for _, e := range expected {
			produced := slices.ContainsFunc(steps, func(s SensitivityStep) bool {
				return s.StepID == e.StepID && (e.Fails && s.Error != "" || !e.Fails && sizeOf(t, s, e.Output) > 0)
			})
			want := completed[e.ScanTarget] && !produced
			if want {
				n++
			}
			if slices.Contains(got, e) != want {
				t.Fatalf("%+v: stale %v, want %v\nsteps %+v\ncompleted %v", e, !want, want, steps, completed)
			}
		}
		if len(got) != n {
			t.Fatalf("%d stale entries, want %d: %+v", len(got), n, got)
		}
	})
}

func expectedYAML(e ExpectedChange) string {
	effect := "  fails: true\n"
	if !e.Fails {
		effect = fmt.Sprintf("  output: %q\n  max_change: %s\n", e.Output, strconv.FormatFloat(e.MaxChange, 'g', -1, 64))
	}
	return fmt.Sprintf("- path: %q\n  target: %q\n  point: %q\n  input: %q\n  direction: %s\n%s  rationale: %q\n  approver: %q\n",
		e.Path, e.Target, e.Point, e.Input, e.Direction, effect, e.Rationale, e.Approver)
}

func TestExpectedEntriesLeaveOutKnownChangesOnly(t *testing.T) {
	const why = "The fee is capped at 500, so it stops growing here."
	entries := func(e ExpectedChange) []ExpectedChange {
		t.Helper()
		e.ScanTarget, e.Rationale, e.Approver = ScanTarget{feesPath, feesTarget}, why, "brandon"
		got, err := ParseExpectedSensitivity(ExpectedSensitivityFile, []byte(expectedYAML(e)))
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	fee := func(value string) map[string]OutputValues { return map[string]OutputValues{"fee": {"100", value}} }
	steps := func(capped string) []SensitivityStep {
		return []SensitivityStep{
			stepOf("at_cap", "amount", "up", fee(capped)),
			stepOf("at_cap", "amount", "down", fee("99")),
			stepOf("at_cap", "rate", "up", fee("98")),
			stepOf("at_cap", "rate", "down", fee("97")),
		}
	}
	feeCap := entries(ExpectedChange{StepID: StepID{Point: "at_cap", Input: "amount", Direction: "up"}, Output: "fee", MaxChange: 0.2})
	values := func(cs []SensitivityChange) []string {
		var out []string
		for _, c := range cs {
			out = append(out, c.Value)
		}
		return out
	}
	if got := values(RankSensitivity(steps("85"), nil)); !slices.Equal(got, []string{"85", "97", "98"}) {
		t.Errorf("without an entry the reported values are %v", got)
	}
	if got := values(RankSensitivity(steps("85"), feeCap)); !slices.Equal(got, []string{"97", "98", "99"}) {
		t.Errorf("known cap: reported values %v, want the next largest change in place of 85", got)
	}
	if got, want := RankSensitivity(steps("40"), feeCap), RankSensitivity(steps("40"), nil); !slices.Equal(got, want) || got[0].Value != "40" {
		t.Errorf("known change grows: reported %+v, want %+v as without an entry", got, want)
	}

	crash := stepOf("first_day", "days", "down", nil)
	crash.Error = "ZeroDivisionError: division by zero"
	known := entries(ExpectedChange{StepID: StepID{Point: "first_day", Input: "days", Direction: "down"}, Fails: true})
	if got := RankSensitivity([]SensitivityStep{crash}, known); len(got) != 0 {
		t.Errorf("known failure: reported %+v", got)
	}
	if got := RankSensitivity([]SensitivityStep{crash}, nil); len(got) != 1 || got[0].Error != crash.Error {
		t.Errorf("unknown failure: reported %+v", got)
	}
}

func TestLoadExpectedSensitivity(t *testing.T) {
	if got, err := LoadExpectedSensitivity(t.TempDir()); err != nil || len(got) != 0 {
		t.Errorf("no file: got %+v, %v; absence is not an error", got, err)
	}
	unreadable := t.TempDir()
	if err := os.Mkdir(filepath.Join(unreadable, ExpectedSensitivityFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := LoadExpectedSensitivity(unreadable); err == nil {
		t.Errorf("unreadable file: got %+v and no error", got)
	}
	data, err := os.ReadFile(filepath.Join(expectedSensitivityFixtures, "valid", "entries.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeFile(t, dir, ExpectedSensitivityFile, string(data))
	got, err := LoadExpectedSensitivity(dir)
	if err != nil || len(got) != 2 || got[0].MaxChange != 0.2 || got[0].Fails || !got[1].Fails {
		t.Errorf("valid file: got %+v, %v; want a change of at most 0.2 and a failure", got, err)
	}
}

var expectedEntry = rapid.Custom(func(t *rapid.T) ExpectedChange {
	text := rapid.StringMatching(`[a-zé:#'"\\ ]{1,8}`)
	e := ExpectedChange{
		StepID: StepID{
			ScanTarget: rapid.SampledFrom(scanTargets).Draw(t, "target"),
			Point:      rapid.OneOf(rapid.Just("at_cap"), text).Draw(t, "point"),
			Input:      rapid.SampledFrom([]string{"amount", "days"}).Draw(t, "input"),
			Direction:  rapid.SampledFrom([]string{"up", "down"}).Draw(t, "direction"),
		},
		Rationale: "The rule behind it: " + text.Draw(t, "rationale"),
		Approver:  "brandon",
	}
	if e.Fails = rapid.Bool().Draw(t, "fails"); !e.Fails {
		e.Output = rapid.SampledFrom(scanOutputs).Draw(t, "output")
		e.MaxChange = rapid.OneOf(rapid.SampledFrom([]float64{0.2, 1, 2, 5e-324}), rapid.Float64Range(1e-9, 2)).Draw(t, "max change")
	}
	return e
})

func TestParseExpectedSensitivityKeepsEveryEntryAndRejectsASecondForOneChange(t *testing.T) {
	type change struct {
		StepID
		output string
	}
	rapid.Check(t, func(t *rapid.T) {
		entries := rapid.SliceOfNDistinct(expectedEntry, 1, 6, func(e ExpectedChange) change { return change{e.StepID, e.Output} }).Draw(t, "entries")
		var b strings.Builder
		for _, e := range entries {
			b.WriteString(expectedYAML(e))
		}
		if got, err := ParseExpectedSensitivity(ExpectedSensitivityFile, []byte(b.String())); err != nil || !reflect.DeepEqual(got, entries) {
			t.Fatalf("got %+v, %v\nwant %+v\n%s", got, err, entries, b.String())
		}

		again := rapid.SampledFrom(entries).Draw(t, "repeated")
		if !again.Fails {
			again.MaxChange = rapid.SampledFrom([]float64{again.MaxChange, 0.5}).Draw(t, "other max change")
		}
		again.Rationale = "Another reason for the same change."
		line := strings.Count(b.String(), "\n") + 1
		b.WriteString(expectedYAML(again))
		got, err := ParseExpectedSensitivity(ExpectedSensitivityFile, []byte(b.String()))
		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%s: line %d,", ExpectedSensitivityFile, line)) {
			t.Fatalf("got %+v, %v; want an error at line %d, the second entry\n%s", got, err, line, b.String())
		}
	})
}

func repeatsAChange(doc decode.Doc) bool {
	seen := map[string]bool{}
	for _, it := range doc.Value.([]any) {
		m := it.(map[string]any)
		k := fmt.Sprintf("%q %q %q %q %q %q", m["path"], m["target"], m["point"], m["input"], m["direction"], m["output"])
		if seen[k] {
			return true
		}
		seen[k] = true
	}
	return false
}

func checkRejected(t *testing.T, data []byte, err error) {
	t.Helper()
	le, ok := errors.AsType[*LoadError](err)
	if !ok || len(le.Problems) == 0 {
		t.Fatalf("%v is not an error that lists problems", err)
	}
	doc, derr := decode.YAML(data)
	if de, ok := errors.AsType[*decode.Error](derr); ok {
		if le.Problems[0].Line != de.Line {
			t.Fatalf("%v does not give line %d of %v", err, de.Line, de)
		}
		return
	}
	for _, p := range le.Problems {
		if p.Line == 0 {
			t.Fatalf("a problem has no line: %v", err)
		}
	}
	if vs, verr := schemas.Validate(schemas.ExpectedSensitivity, data); verr == nil && len(vs) == 0 && !repeatsAChange(doc) {
		t.Fatalf("a valid file without repeats is rejected: %v", err)
	}
}

func FuzzParseExpectedSensitivity(f *testing.F) {
	addFixtureSeeds(f,
		expectedSensitivityFixtures+"/valid/*.yaml",
		expectedSensitivityFixtures+"/invalid/*.yaml",
	)
	entry := expectedYAML(ExpectedChange{
		StepID: StepID{ScanTarget{feesPath, feesTarget}, "at_cap", "amount", "up"},
		Output: "fee", MaxChange: 0.2, Rationale: "The fee is capped at 500.", Approver: "brandon",
	})
	f.Add([]byte(entry + entry))
	f.Add([]byte(entry + "  approver: twice\n"))
	f.Add([]byte(entry + "- [\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		got, err := ParseExpectedSensitivity(ExpectedSensitivityFile, data)
		if err != nil {
			if !strings.Contains(err.Error(), ExpectedSensitivityFile) {
				t.Fatalf("%v does not name the file", err)
			}
			checkRejected(t, data, err)
			return
		}
		if vs, verr := schemas.Validate(schemas.ExpectedSensitivity, data); verr != nil || len(vs) > 0 {
			t.Fatalf("accepted, but the schema rejects it: %v %v", verr, vs)
		}
		doc, err := decode.YAML(data)
		if err != nil || repeatsAChange(doc) || len(got) != len(doc.Value.([]any)) {
			t.Fatalf("%d entries read from %v (%v), which must hold as many, each for another change", len(got), doc.Value, err)
		}
		for _, e := range got {
			if e.Fails != (e.Output == "") || e.Fails != (e.MaxChange == 0) || e.MaxChange < 0 || e.MaxChange > 2 {
				t.Fatalf("%+v is neither a failure nor a change of a size in (0, 2]", e)
			}
		}
	})
}
