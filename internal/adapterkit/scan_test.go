package adapterkit

import (
	"encoding/json"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/hello-world-bfree/assure/internal/adapterproto"
	"github.com/hello-world-bfree/assure/schemas"
)

const (
	scanPath = "src/fees_sensitivity.py"
	scanName = "fees_sensitivity"
)

// finiteText mixes in text a float64 would change, and a number that a float64 rounds to zero.
var finiteText = rapid.OneOf(
	rapid.StringMatching(`-?(0|[1-9][0-9]{0,25})(\.[0-9]{1,10})?([eE][+-]?[0-9]{1,2})?`),
	rapid.SampledFrom([]string{"0", "-0.00", "0e5", "1.7976931348623157e308", "1e-400"}),
)

var positiveText = rapid.OneOf(
	rapid.StringMatching(`[1-9][0-9]{0,20}(\.[0-9]{1,10})?([eE][+-]?[0-9]{1,2})?`),
	rapid.StringMatching(`0\.0{0,10}[1-9]([eE][+-]?[0-9]{1,2})?`),
	rapid.Just("1e-400"),
)

// unusableText is not finite, or not a decimal in the schema's form.
var unusableText = rapid.SampledFrom([]string{
	"NaN", "nan", "Infinity", "-Infinity", "inf", "1e400", "-1e400", "9E+999999999999",
	"", " ", "+1", ".5", "1.", "01", "0x10", "1_000", "1,5", " 1", "1 ", "1\n", "1e", "None", "١",
})

var failureText = rapid.OneOf(
	rapid.SampledFrom([]string{"", " \n", "division by zero", "Traceback:\n  line 1\nZeroDivisionError: é"}),
	rapid.StringMatching(`[a-z"\\]{1,20}`),
)

const (
	basePoint = iota
	oneStep
	rerun
)

// driverRun is one run and the effect the spec gives it, known from how the run was drawn.
type driverRun struct {
	kind  int
	point string
	line  string
	// failed is set for a run at a base point that fails, a step that fails, and a rerun that differs.
	failed bool
	// message is text the report must hold when the run failed.
	message string
	step    adapterproto.Measurement
}

type drawnScan struct {
	header string
	runs   []driverRun
	steps  int
}

type drawnStep struct {
	Input string `json:"input"`
	Step  string `json:"step"`
}

type drawnPoint struct {
	Name   string   `json:"name"`
	Inputs []string `json:"inputs"`
}

func jsonLine(t fataler, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("%v", err)
	}
	return string(data) + "\n"
}

func drawDeclaration(t *rapid.T) (points []drawnPoint, steps []drawnStep) {
	var stepped []string
	for _, input := range rapid.SliceOfNDistinct(rapid.SampledFrom([]string{"rate", "days", "amount"}), 1, 3, rapid.ID).Draw(t, "stepped inputs") {
		steps = append(steps, drawnStep{input, positiveText.Draw(t, "step")})
		stepped = append(stepped, input)
	}
	for _, name := range rapid.SliceOfNDistinct(rapid.SampledFrom([]string{"month_end", "at cap", "fälle"}), 1, 3, rapid.ID).Draw(t, "points") {
		inputs := stepped
		if rapid.Bool().Draw(t, "has an input without a step") {
			inputs = append(slices.Clone(stepped), "currency")
		}
		points = append(points, drawnPoint{name, rapid.Permutation(inputs).Draw(t, "inputs")})
	}
	return points, steps
}

func headerLine(t fataler, points []drawnPoint, steps []drawnStep) string {
	t.Helper()
	return jsonLine(t, map[string]any{"points": points, "steps": steps})
}

func drawOutputs(t *rapid.T, names []string) map[string]string {
	outputs := map[string]string{}
	for _, name := range names {
		outputs[name] = finiteText.Draw(t, "output "+name)
	}
	return outputs
}

// failedRun draws a run that is a failure at a base point and at a step.
func failedRun(t *rapid.T, base map[string]string) (line, message string) {
	names := slices.Sorted(maps.Keys(base))
	switch rapid.SampledFrom([]string{"error", "not finite", "no outputs"}).Draw(t, "failure") {
	case "error":
		text := failureText.Draw(t, "error")
		return jsonLine(t, map[string]any{"error": text}), strings.TrimSpace(text)
	case "not finite":
		outputs := drawOutputs(t, names)
		outputs[rapid.SampledFrom(names).Draw(t, "bad output")] = unusableText.Draw(t, "bad number")
		return jsonLine(t, map[string]any{"outputs": outputs}), ""
	}
	return jsonLine(t, map[string]any{"outputs": map[string]string{}}), ""
}

func drawStepRun(t *rapid.T, point string, step drawnStep, direction string, base map[string]string) driverRun {
	r := driverRun{kind: oneStep, point: point, step: adapterproto.Measurement{
		Target: scanName, Path: scanPath, Point: point, Input: step.Input, Step: step.Step, Direction: direction,
	}}
	names := slices.Sorted(maps.Keys(base))
	outcome := rapid.SampledFrom([]string{"unchanged", "changed", "extra output", "unusable extra output", "omitted output", "failed"}).Draw(t, "outcome")
	outputs := maps.Clone(base)
	switch outcome {
	case "failed":
		r.failed = true
		r.line, r.message = failedRun(t, base)
		return r
	case "omitted output":
		r.failed = true
		delete(outputs, rapid.SampledFrom(names).Draw(t, "omitted"))
	case "unusable extra output":
		r.failed = true
		outputs["only here"] = unusableText.Draw(t, "bad extra")
		r.line = jsonLine(t, map[string]any{"outputs": outputs})
		return r
	case "changed", "extra output":
		outputs = drawOutputs(t, names)
	}
	if !r.failed {
		r.step.Outputs = map[string]adapterproto.OutputChange{}
		for _, name := range names {
			r.step.Outputs[name] = adapterproto.OutputChange{Base: base[name], Value: outputs[name]}
		}
	}
	// An output the base point lacks does not make up for one that the step omits.
	if outcome == "extra output" || r.failed && rapid.Bool().Draw(t, "renamed") {
		outputs["only here"] = finiteText.Draw(t, "extra")
	}
	r.line = jsonLine(t, map[string]any{"outputs": outputs})
	return r
}

// differentRerun is the second run of a base point, changed as little as a difference can be.
func differentRerun(t *rapid.T, base map[string]string) string {
	outputs := maps.Clone(base)
	name := rapid.SampledFrom(slices.Sorted(maps.Keys(base))).Draw(t, "differing output")
	switch rapid.SampledFrom([]string{"spelling", "omitted", "extra", "error"}).Draw(t, "difference") {
	case "spelling":
		same := outputs[name] + "e0"
		if i := strings.IndexAny(outputs[name], "eE"); i >= 0 {
			same = outputs[name][:i] + ".0" + outputs[name][i:]
			if strings.Contains(outputs[name][:i], ".") {
				same = outputs[name][:i] + "0" + outputs[name][i:]
			}
		}
		outputs[name] = same
	case "omitted":
		delete(outputs, name)
	case "extra":
		outputs["only here"] = "1"
	case "error":
		return jsonLine(t, map[string]any{"error": failureText.Draw(t, "rerun error")})
	}
	return jsonLine(t, map[string]any{"outputs": outputs})
}

// drawScan draws everything a driver writes when nothing stops it. flaw is the kind of run that goes
// wrong at one of the points, or -1. Steps fail at any time, since that ends nothing.
func drawScan(t *rapid.T, flaw int) drawnScan {
	points, steps := drawDeclaration(t)
	d := drawnScan{header: headerLine(t, points, steps), steps: 2 * len(points) * len(steps)}
	flawed := rapid.IntRange(0, len(points)-1).Draw(t, "flawed point")
	for i, p := range points {
		names := rapid.SliceOfNDistinct(rapid.SampledFrom([]string{"fee", "balance", "días"}), 1, 3, rapid.ID).Draw(t, "output names")
		base := drawOutputs(t, names)
		line := jsonLine(t, map[string]any{"outputs": base})
		first := driverRun{kind: basePoint, point: p.Name, line: line}
		if flaw == basePoint && i == flawed {
			first.failed = true
			first.line, first.message = failedRun(t, base)
		}
		d.runs = append(d.runs, first)
		for _, step := range steps {
			for _, direction := range []string{"up", "down"} {
				d.runs = append(d.runs, drawStepRun(t, p.Name, step, direction, base))
			}
		}
		second := driverRun{kind: rerun, point: p.Name, line: line}
		if flaw == rerun && i == flawed {
			second.failed = true
			second.line = differentRerun(t, base)
		}
		d.runs = append(d.runs, second)
	}
	return d
}

func anyFlaw() *rapid.Generator[int] { return rapid.SampledFrom([]int{-1, basePoint, rerun}) }

// basesOnly is what a discovery run of the same declaration writes.
func (d drawnScan) basesOnly() drawnScan {
	d.runs = slices.DeleteFunc(slices.Clone(d.runs), func(r driverRun) bool { return r.kind != basePoint })
	return d
}

func (d drawnScan) text() string {
	var b strings.Builder
	b.WriteString(d.header)
	for _, r := range d.runs {
		b.WriteString(r.line)
	}
	return b.String()
}

type scanWant struct {
	status string
	// reason holds texts that must all be in the reason.
	reason []string
	steps  []driverRun
}

// after is the model: what the spec says of a scan whose first n runs completed.
func (d drawnScan) after(n int) scanWant {
	w := scanWant{status: "ran"}
	for _, r := range d.runs[:max(n, 0)] {
		switch {
		case r.kind == oneStep:
			w.steps = append(w.steps, r)
		case r.failed && r.kind == basePoint:
			return scanWant{status: "failing", reason: []string{r.point, r.message}}
		case r.failed:
			w.status, w.reason = "not-run", []string{"not repeatable"}
		}
	}
	if len(w.steps) == 0 {
		w.status = "not-run"
	}
	if w.status != "ran" {
		w.steps = nil
	}
	return w
}

func (d drawnScan) check(t fataler, s Scan, w scanWant) {
	t.Helper()
	in := adapterproto.CampaignTarget{Name: scanName, Path: scanPath, FoundBy: "coverage", Seconds: 1.5}
	got, measured := s.Report(in)
	want := in
	want.Kind, want.Status, want.Reason = "sensitivity", w.status, got.Reason
	if w.status == "ran" {
		want.Reason, want.Runs, want.StepsRun, want.StepsDeclared = "", 1, len(w.steps), d.steps
	} else if got.Reason == "" {
		t.Fatalf("%s without a reason", got.Status)
	}
	if got != want {
		t.Fatalf("reported %+v, want %+v", got, want)
	}
	for _, text := range w.reason {
		if !strings.Contains(got.Reason, text) {
			t.Fatalf("the reason is %q, want it to hold %q", got.Reason, text)
		}
	}
	if len(measured) != len(w.steps) {
		t.Fatalf("%d measurements, want the %d completed steps: %+v", len(measured), len(w.steps), measured)
	}
	for i, r := range w.steps {
		m := measured[i]
		if (m.Error != "") != r.failed || !strings.Contains(m.Error, r.message) {
			t.Fatalf("step %d has the error %q, want one: %v, holding %q; the driver wrote %s", i, m.Error, r.failed, r.message, r.line)
		}
		m.Error = ""
		if !sameMeasurement(m, r.step) {
			t.Fatalf("step %d is %+v, want %+v; the driver wrote %s", i, m, r.step, r.line)
		}
	}
}

func sameMeasurement(a, b adapterproto.Measurement) bool {
	return a.Target == b.Target && a.Path == b.Path && a.Point == b.Point && a.Input == b.Input && a.Step == b.Step &&
		a.Direction == b.Direction && (a.Outputs == nil) == (b.Outputs == nil) && maps.Equal(a.Outputs, b.Outputs)
}

func mustReadScan(t fataler, file, text string, baseOnly bool) Scan {
	t.Helper()
	writeFile(t, file, text)
	s, err := ReadScan(file, scanPath, scanName, baseOnly)
	if err != nil {
		t.Fatalf("ReadScan: %v, for\n%s", err, text)
	}
	return s
}

// drawCut favors the places next to a line end, where a completed run and one cut off differ by a byte.
func drawCut(t *rapid.T, text string) int {
	header := strings.Index(text, "\n")
	var ends []int
	for i := range len(text) {
		if text[i] == '\n' {
			ends = append(ends, i, i+1)
		}
	}
	return rapid.OneOf(
		rapid.Just(len(text)),
		rapid.SampledFrom(ends),
		rapid.IntRange(0, header),
		rapid.IntRange(0, len(text)),
	).Draw(t, "cut at")
}

func TestScanKeepsExactlyTheCompletedRuns(t *testing.T) {
	file := filepath.Join(t.TempDir(), "results")
	rapid.Check(t, func(t *rapid.T) {
		d := drawScan(t, anyFlaw().Draw(t, "flaw"))
		text := d.text()
		cut := drawCut(t, text)
		completed := strings.Count(text[:cut], "\n") - 1
		d.check(t, mustReadScan(t, file, text[:cut], false), d.after(completed))
	})
}

func TestScanWithoutAFileIsNotRun(t *testing.T) {
	s, err := ReadScan(filepath.Join(t.TempDir(), "absent"), scanPath, scanName, false)
	if err != nil {
		t.Fatal(err)
	}
	drawnScan{}.check(t, s, scanWant{status: "not-run"})
}

// Discovery asks only whether a base point fails, and takes no steps to report.
func TestDiscoveryRunFindsTheFailingBasePoint(t *testing.T) {
	file := filepath.Join(t.TempDir(), "results")
	rapid.Check(t, func(t *rapid.T) {
		d := drawScan(t, anyFlaw().Draw(t, "flaw")).basesOnly()
		text := d.text()
		cut := drawCut(t, text)
		s := mustReadScan(t, file, text[:cut], true)
		want := d.after(strings.Count(text[:cut], "\n") - 1)
		if (s.Failure != "") != (want.status == "failing") || s.Malformed != "" || s.Unrepeatable || len(s.Measurements) > 0 {
			t.Fatalf("read %+v, want a failure: %v, and nothing else", s, want.status == "failing")
		}
		for _, text := range want.reason {
			if !strings.Contains(s.Failure, text) {
				t.Fatalf("the failure is %q, want it to hold %q", s.Failure, text)
			}
		}
	})
}

// drawMalformed returns the header of a declaration with one problem, and the names its reason must hold.
func drawMalformed(t *rapid.T) (header string, names []string) {
	points, steps := drawDeclaration(t)
	step := &steps[rapid.IntRange(0, len(steps)-1).Draw(t, "bad step")]
	point := &points[rapid.IntRange(0, len(points)-1).Draw(t, "bad point")]
	switch rapid.SampledFrom([]string{"no points", "no steps", "zero", "negative", "not a number", "input lacking", "unnamed point", "unnamed input", "repeated point", "repeated input", "found by the driver"}).Draw(t, "problem") {
	case "no points":
		points, names = points[:0], []string{"point"}
	case "no steps":
		steps, names = steps[:0], []string{"step"}
	case "zero":
		step.Step, names = rapid.SampledFrom([]string{"0", "0.0", "0e5", "0.000", "0E-3", "0.00e+12"}).Draw(t, "zero"), []string{step.Input}
	case "negative":
		step.Step = "-" + rapid.OneOf(positiveText, rapid.SampledFrom([]string{"0", "0.0", "0e5"})).Draw(t, "negated")
		names = []string{step.Input}
	case "not a number":
		step.Step, names = unusableText.Draw(t, "step text"), []string{step.Input}
	case "input lacking":
		point.Inputs = slices.DeleteFunc(slices.Clone(point.Inputs), func(input string) bool { return input == step.Input })
		names = []string{step.Input, point.Name}
	case "unnamed point":
		point.Name = ""
	case "unnamed input":
		for i := range points {
			points[i].Inputs = append(slices.Clone(points[i].Inputs), "")
		}
		step.Input = ""
	case "repeated point":
		names = []string{point.Name}
		again := drawnPoint{point.Name, rapid.Permutation(point.Inputs).Draw(t, "inputs again")}
		points = slices.Insert(points, rapid.IntRange(0, len(points)).Draw(t, "repeated at"), again)
	case "repeated input":
		names = []string{step.Input}
		again := drawnStep{step.Input, positiveText.Draw(t, "step again")}
		steps = slices.Insert(steps, rapid.IntRange(0, len(steps)).Draw(t, "repeated at"), again)
	case "found by the driver":
		return jsonLine(t, map[string]any{"malformed": "POINTS is a list"}), []string{"POINTS is a list"}
	}
	return headerLine(t, points, steps), names
}

func TestMalformedDeclarationIsNotRunAndNamesTheProblem(t *testing.T) {
	file := filepath.Join(t.TempDir(), "results")
	rapid.Check(t, func(t *rapid.T) {
		header, names := drawMalformed(t)
		s := mustReadScan(t, file, header, rapid.Bool().Draw(t, "discovery"))
		if s.Malformed == "" {
			t.Fatalf("not malformed: %s", header)
		}
		if rapid.Bool().Draw(t, "crashed") {
			s.Crashed(scanPath, scanName, "exit status 1")
		}
		drawnScan{}.check(t, s, scanWant{status: "not-run", reason: names})
	})
}

func TestDeclarationThatDoesNotLoadIsFailing(t *testing.T) {
	file := filepath.Join(t.TempDir(), "results")
	rapid.Check(t, func(t *rapid.T) {
		// The driver leaves the field out when there is no error, so empty text cannot stand for one.
		text := rapid.Map(failureText, func(s string) string { return s + "\n" }).Draw(t, "error")
		s := mustReadScan(t, file, jsonLine(t, map[string]any{"error": text}), rapid.Bool().Draw(t, "discovery"))
		if rapid.Bool().Draw(t, "crashed") {
			s.Crashed(scanPath, scanName, "exit status 1")
		}
		drawnScan{}.check(t, s, scanWant{status: "failing", reason: []string{strings.TrimSpace(text)}})
	})
}

func TestReadScanRejectsWhatIsNotAResult(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "results")
	rapid.Check(t, func(t *rapid.T) {
		d := drawScan(t, -1)
		at := rapid.IntRange(0, len(d.runs)).Draw(t, "bad line")
		if at == len(d.runs) {
			d.runs = append(d.runs, d.runs[0])
		} else {
			d.runs[at].line = rapid.SampledFrom([]string{"\n", "not json\n", "{}\n", "[]\n", `{"outputs":{"fee":1}}` + "\n", `{"outputs":{"fee":"1"},"error":"x"}` + "\n"}).Draw(t, "line")
		}
		text := d.text()
		if rapid.Bool().Draw(t, "in the header") {
			text = rapid.SampledFrom([]string{"\n", "not json\n", "[]\n"}).Draw(t, "header") + text
		}
		writeFile(t, file, text)
		if s, err := ReadScan(file, scanPath, scanName, false); err == nil || !strings.Contains(err.Error(), scanPath) {
			t.Fatalf("ReadScan = %+v, %v, want an error naming the declaration, for\n%s", s, err, text)
		}
	})
	if _, err := ReadScan(dir, scanPath, scanName, false); err == nil {
		t.Error("no error for a result file that cannot be read")
	}
}

func TestCrashIsChargedToTheRunThatWasGoing(t *testing.T) {
	file := filepath.Join(t.TempDir(), "results")
	const reason = "signal: segmentation fault"
	rapid.Check(t, func(t *rapid.T) {
		d := drawScan(t, -1)
		discovery := rapid.Bool().Draw(t, "discovery")
		if discovery {
			d = d.basesOnly()
		}
		lines := strings.SplitAfter(strings.TrimSuffix(d.text(), "\n"), "\n")
		lines[len(lines)-1] += "\n"
		ended := rapid.OneOf(rapid.IntRange(0, 2), rapid.IntRange(0, len(lines)), rapid.IntRange(len(lines)-1, len(lines))).Draw(t, "complete lines")
		text := strings.Join(lines[:ended], "")
		if ended < len(lines) && rapid.Bool().Draw(t, "cut off mid-line") {
			text += lines[ended][:len(lines[ended])/2]
		}
		s := mustReadScan(t, file, text, discovery)

		completed := ended - 1
		var want scanWant
		switch {
		case completed < 0:
			want = scanWant{status: "failing", reason: []string{reason}}
		case completed == len(d.runs):
			want = d.after(completed)
		default:
			r := &d.runs[completed]
			r.failed, r.message, r.step.Outputs = true, reason, nil
			want = d.after(completed + 1)
		}
		s.Crashed(scanPath, scanName, reason)
		d.check(t, s, want)
	})
}

func TestCrashAfterAFailedBasePointKeepsTheFailure(t *testing.T) {
	file := filepath.Join(t.TempDir(), "results")
	rapid.Check(t, func(t *rapid.T) {
		d := drawScan(t, basePoint)
		// The target is not perturbed after a failure, so the driver ends at that line.
		n := 1 + slices.IndexFunc(d.runs, func(r driverRun) bool { return r.kind == basePoint && r.failed })
		d.runs = d.runs[:n]
		s := mustReadScan(t, file, d.text(), false)
		before := s.Failure
		s.Crashed(scanPath, scanName, "exit status 1")
		d.check(t, s, d.after(n))
		if s.Failure != before {
			t.Fatalf("the failure became %q, was %q", s.Failure, before)
		}
	})
}

// FuzzReadScan: any bytes are an error or a report that the response's schema accepts.
func FuzzReadScan(f *testing.F) {
	const header = `{"points":[{"name":"p","inputs":["x"]}],"steps":[{"input":"x","step":"1"}]}` + "\n"
	const twoRuns = `{"outputs":{"fee":"1"}}` + "\n" + `{"outputs":{"fee":"2"}}` + "\n"
	for _, results := range []string{
		"", `{"outputs":{"fee":"1"}}`, `{"outputs":{"fee":"1"}}` + "\n",
		`{"outputs":{"fee":"1"}}` + "\n" + `{"outputs":{"fee":"2","other":"x"}}` + "\n" + `{"error":""}` + "\n" + `{"outputs":{"fee":"1.0"}}` + "\n",
		`{"outputs":{"":"1"}}` + "\n" + `{"outputs":{"":"2"}}` + "\n",
		`{"outputs":{"fee":null}}` + "\n", `{"outputs":{}}` + "\n", `{"error":"\ud800"}` + "\n",
	} {
		f.Add([]byte(header+results), true)
		f.Add([]byte(header+results), false)
	}
	for _, other := range []string{
		"", "null\n", "{}\n", `{"error":"x"}` + "\n", `{"malformed":" "}` + "\n",
		`{"points":[{"name":"","inputs":["x"]}],"steps":[{"input":"x","step":"1"}]}` + "\n" + twoRuns,
		`{"points":[{"name":"p","inputs":[""]}],"steps":[{"input":"","step":"1"}]}` + "\n" + twoRuns,
	} {
		f.Add([]byte(other), false)
	}
	f.Fuzz(func(t *testing.T, data []byte, crashed bool) {
		file := filepath.Join(t.TempDir(), "results")
		writeFile(t, file, string(data))
		s, err := ReadScan(file, scanPath, scanName, false)
		if err != nil {
			return
		}
		if crashed {
			s.Crashed(scanPath, scanName, "exit status 1")
		}
		c := EmptyCampaign()
		c.ToolVersions["python"] = "3.14.0"
		target, measured := s.Report(adapterproto.CampaignTarget{Name: scanName, Path: scanPath, FoundBy: "name"})
		c.Targets, c.Measurements = append(c.Targets, target), append(c.Measurements, measured...)
		response := jsonLine(t, campaignResponse{Protocol: 1, Campaign: c})
		if vs, err := schemas.Validate(schemas.AdapterCampaign, []byte(response)); err != nil || len(vs) > 0 {
			t.Fatalf("invalid response: %v %v\n%s", err, vs, response)
		}
	})
}
