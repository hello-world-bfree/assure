package adapterkit

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/hello-world-bfree/assure/internal/adapterproto"
)

// Scan is what a sensitivity driver wrote to its result file before it ended.
//
// The first line describes the declaration, and each later line is the result of one run, in the order
// of runs. A line is written once its run has ended, so the first run without one is the run that was
// going when the driver stopped.
type Scan struct {
	// Malformed is why the declaration cannot be run, and Failure is why a base point failed.
	Malformed string
	Failure   string
	// Unrepeatable is set when a base point gave other outputs the second time.
	Unrepeatable bool
	Declared     int
	Measurements []adapterproto.Measurement
	unfinished   *scanRun
	started      bool
}

type scanHeader struct {
	// Malformed and Error replace the rest: the declaration has the wrong shape, or failed to load.
	Malformed string `json:"malformed"`
	Error     string `json:"error"`
	Points    []struct {
		Name   string   `json:"name"`
		Inputs []string `json:"inputs"`
	} `json:"points"`
	Steps []struct {
		Input string `json:"input"`
		Step  string `json:"step"`
	} `json:"steps"`
}

type scanLine struct {
	Outputs map[string]string `json:"outputs"`
	Error   *string           `json:"error"`
}

type scanRun struct {
	point                  string
	input, step, direction string // empty for a run at the base point
	again                  bool
}

// ReadScan reads the results for the target name in path. baseOnly is set for a discovery run, which
// runs each base point once and takes no steps. A last line without a newline is ignored.
func ReadScan(file, path, name string, baseOnly bool) (Scan, error) {
	data, err := os.ReadFile(file)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return Scan{}, err
	}
	lines := bytes.Split(data, []byte("\n"))
	lines = lines[:len(lines)-1]
	if len(lines) == 0 {
		return Scan{}, nil
	}
	var h scanHeader
	if err := json.Unmarshal(lines[0], &h); err != nil {
		return Scan{}, fmt.Errorf("sensitivity driver for %s: line 1: %w", path, err)
	}
	s := Scan{started: true, Malformed: h.problem()}
	if s.Malformed != "" {
		return s, nil
	}
	if h.Error != "" {
		s.Failure = CapText([]byte(h.Error))
		return s, nil
	}
	s.Declared = 2 * len(h.Points) * len(h.Steps)
	runs := h.runs(baseOnly)
	if len(lines)-1 > len(runs) {
		return Scan{}, fmt.Errorf("sensitivity driver for %s: %d results for %d runs", path, len(lines)-1, len(runs))
	}
	if err := s.addRuns(lines[1:], runs, path, name); err != nil {
		return Scan{}, err
	}
	return s, nil
}

func (s *Scan) addRuns(lines [][]byte, runs []scanRun, path, name string) error {
	var base map[string]string
	for i, line := range lines {
		var l scanLine
		if err := json.Unmarshal(line, &l); err != nil {
			return fmt.Errorf("sensitivity driver for %s: line %d: %w", path, i+2, err)
		}
		if (l.Outputs == nil) == (l.Error == nil) {
			return fmt.Errorf("sensitivity driver for %s: line %d: want either outputs or an error", path, i+2)
		}
		r := runs[i]
		switch {
		case r.again:
			if l.Error != nil || !maps.Equal(base, l.Outputs) {
				s.Unrepeatable = true
			}
		case r.input == "":
			if base = l.Outputs; l.problem(base) != "" {
				s.Failure = baseFailure(r.point, l.problem(base))
				return nil
			}
		default:
			s.Measurements = append(s.Measurements, r.measurement(path, name, base, l))
		}
	}
	if len(lines) < len(runs) {
		s.unfinished = &runs[len(lines)]
	}
	return nil
}

func (h scanHeader) problem() string {
	switch {
	case h.Malformed != "":
		return CapText([]byte(h.Malformed))
	case h.Error != "":
		return ""
	case len(h.Points) == 0:
		return "it declares no base points"
	case len(h.Steps) == 0:
		return "it declares no steps"
	}
	points := map[string]bool{}
	for _, p := range h.Points {
		if p.Name == "" {
			return "a base point has an empty name"
		}
		if points[p.Name] {
			return fmt.Sprintf("two base points have the name %q", p.Name)
		}
		points[p.Name] = true
	}
	return h.stepProblem()
}

func (h scanHeader) stepProblem() string {
	inputs := map[string]bool{}
	for _, st := range h.Steps {
		if st.Input == "" {
			return "a step has an empty input name"
		}
		if inputs[st.Input] {
			return fmt.Sprintf("two steps are for the input %q", st.Input)
		}
		inputs[st.Input] = true
		if !isFinite(st.Step) || strings.HasPrefix(st.Step, "-") || isZero(st.Step) {
			return fmt.Sprintf("the step for %q is %s, not a positive number", st.Input, st.Step)
		}
		for _, p := range h.Points {
			if !slices.Contains(p.Inputs, st.Input) {
				return fmt.Sprintf("it has a step for %q, an input that the base point %q lacks", st.Input, p.Name)
			}
		}
	}
	return ""
}

func (h scanHeader) runs(baseOnly bool) []scanRun {
	var runs []scanRun
	for _, p := range h.Points {
		runs = append(runs, scanRun{point: p.Name})
		if baseOnly {
			continue
		}
		for _, st := range h.Steps {
			for _, direction := range []string{"up", "down"} {
				runs = append(runs, scanRun{point: p.Name, input: st.Input, step: st.Step, direction: direction})
			}
		}
		runs = append(runs, scanRun{point: p.Name, again: true})
	}
	return runs
}

// problem is why a run failed, or empty. Every output of the base point must be there. One that only
// this run returned must be finite, but has nothing to compare it with.
func (l scanLine) problem(base map[string]string) string {
	if l.Error != nil {
		if *l.Error == "" {
			return "it failed without a message"
		}
		return CapText([]byte(*l.Error))
	}
	if len(l.Outputs) == 0 {
		return "it returned no outputs"
	}
	for _, name := range slices.Sorted(maps.Keys(base)) {
		if _, ok := l.Outputs[name]; !ok {
			return fmt.Sprintf("it did not return the output %q", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(l.Outputs)) {
		if name == "" {
			return "it returned an output with an empty name"
		}
		if v := l.Outputs[name]; !isFinite(v) {
			return fmt.Sprintf("the output %q is %s, not a finite number", name, CapText([]byte(v)))
		}
	}
	return ""
}

func (r scanRun) measurement(path, name string, base map[string]string, l scanLine) adapterproto.Measurement {
	m := adapterproto.Measurement{Target: name, Path: path, Point: r.point, Input: r.input, Step: r.step, Direction: r.direction}
	if m.Error = l.problem(base); m.Error != "" {
		return m
	}
	m.Outputs = map[string]adapterproto.OutputChange{}
	for out, b := range base {
		m.Outputs[out] = adapterproto.OutputChange{Base: b, Value: l.Outputs[out]}
	}
	return m
}

// Crashed records that the driver ended by itself, for reason, before it finished: the calculation
// killed its own process. It must not be called for a driver that the campaign stopped.
func (s *Scan) Crashed(path, name, reason string) {
	r := s.unfinished
	switch {
	case s.Malformed != "" || s.Failure != "" || s.started && r == nil:
		return
	case !s.started:
		s.Failure = reason
	case r.again:
		s.Unrepeatable = true
	case r.input == "":
		s.Failure = baseFailure(r.point, reason)
	default:
		s.Measurements = append(s.Measurements, r.measurement(path, name, nil, scanLine{Error: &reason}))
	}
	s.unfinished = nil
}

// Report fills in the status of t, whose name, path, and time the caller set, and returns the
// measurements that belong in the response.
func (s Scan) Report(t adapterproto.CampaignTarget) (adapterproto.CampaignTarget, []adapterproto.Measurement) {
	t.Kind, t.Status = adapterproto.SensitivityTarget, "not-run"
	switch {
	case s.Malformed != "":
		t.Reason = "the declaration is malformed: " + s.Malformed
	case s.Failure != "":
		t.Status, t.Reason = "failing", s.Failure
	case s.Unrepeatable:
		t.Reason = "its outputs are not repeatable: a base point gave different outputs when it ran again"
	case len(s.Measurements) == 0:
		t.Reason = "its share of the budget ended before its first step did"
	default:
		t.Status, t.Runs = "ran", 1
		t.StepsRun, t.StepsDeclared = len(s.Measurements), s.Declared
		return t, s.Measurements
	}
	return t, nil
}

func baseFailure(point, reason string) string {
	return fmt.Sprintf("fails at the base point %q: %s", point, reason)
}

// decimalText is the schema's decimal. A number in another form would void the whole response.
var decimalText = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?$`)

func isFinite(s string) bool {
	_, err := strconv.ParseFloat(s, 64)
	return err == nil && decimalText.MatchString(s)
}

func isZero(s string) bool {
	mantissa, _, _ := strings.Cut(strings.ToLower(s), "e")
	return !strings.ContainsAny(mantissa, "123456789")
}
