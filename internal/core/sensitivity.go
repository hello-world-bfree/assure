package core

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/hello-world-bfree/assure/schemas"
)

const (
	ExpectedSensitivityFile = "expected-sensitivity.yaml"
	reportedPerOutput       = 3
)

type ScanTarget struct {
	Path   string
	Target string
}

type StepID struct {
	ScanTarget
	Point     string
	Input     string
	Direction string
}

// SensitivityStep is one run of a target with one input moved. Error is set when the run failed, and
// Outputs otherwise.
type SensitivityStep struct {
	StepID
	Step    string
	Outputs map[string]OutputValues
	Error   string
}

type OutputValues struct {
	Base  string
	Value string
}

// SensitivityChange is a step worth reporting: a change to Output, or a failure when Error is set.
type SensitivityChange struct {
	StepID
	Step   string
	Output string
	OutputValues
	Size   float64
	Median float64
	Error  string
}

// ExpectedChange is one entry of ExpectedSensitivityFile. Output is empty when Fails is set.
type ExpectedChange struct {
	StepID
	Output    string
	MaxChange float64
	Fails     bool
	Rationale string
	Approver  string
}

func LoadExpectedSensitivity(configDir string) ([]ExpectedChange, error) {
	file := filepath.Join(configDir, ExpectedSensitivityFile)
	data, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return ParseExpectedSensitivity(file, data)
}

func ParseExpectedSensitivity(file string, data []byte) ([]ExpectedChange, error) {
	doc, err := validated(schemas.ExpectedSensitivity, file, data)
	if err != nil {
		return nil, err
	}
	p := &problems{doc: doc}
	type key struct {
		StepID
		output string
	}
	seen := map[key]bool{}
	var out []ExpectedChange
	for i, it := range doc.Value.([]any) {
		m := it.(map[string]any)
		e := ExpectedChange{
			StepID: StepID{
				ScanTarget: ScanTarget{Path: m["path"].(string), Target: m["target"].(string)},
				Point:      m["point"].(string),
				Input:      m["input"].(string),
				Direction:  m["direction"].(string),
			},
			Rationale: m["rationale"].(string),
			Approver:  m["approver"].(string),
		}
		what := "failure"
		if _, e.Fails = m["fails"]; !e.Fails {
			e.Output = m["output"].(string)
			e.MaxChange, _ = m["max_change"].(json.Number).Float64()
			what = "change to " + e.Output
		}
		k := key{e.StepID, e.Output}
		if seen[k] {
			p.add(fmt.Sprintf("/%d", i), "unique", "duplicate entry for the %s: %s %s, %s %s at %s", what, e.Path, e.Target, e.Input, e.Direction, e.Point)
			continue
		}
		seen[k] = true
		out = append(out, e)
	}
	return out, p.err(file)
}

// covers allows for rounding: the size of a change from 0.08 to 0.10 is a little over 0.2 as a float64.
// The error is relative to the two values, so a tiny change needs the absolute part.
func (e ExpectedChange) covers(c SensitivityChange) bool {
	return e.sameChange(c) && (e.Fails || c.Size <= e.MaxChange*(1+1e-9)+1e-15)
}

func (e ExpectedChange) sameChange(c SensitivityChange) bool {
	return e.StepID == c.StepID && e.Fails == (c.Error != "") && e.Output == c.Output
}

// RankSensitivity returns every failed step and, for each output of each target, the largest changes,
// without those that expected covers. Steps are in declared order, which breaks ties. The median counts
// expected changes too, so approving one does not shift the scale the others are judged by.
func RankSensitivity(steps []SensitivityStep, expected []ExpectedChange) []SensitivityChange {
	type output struct {
		ScanTarget
		name string
	}
	var failed []SensitivityChange
	var order []output
	changes := map[output][]SensitivityChange{}
	for _, c := range sensitivityChanges(steps) {
		if c.Error != "" {
			failed = append(failed, c)
			continue
		}
		o := output{c.ScanTarget, c.Output}
		if changes[o] == nil {
			order = append(order, o)
		}
		changes[o] = append(changes[o], c)
	}
	isExpected := func(c SensitivityChange) bool {
		return slices.ContainsFunc(expected, func(e ExpectedChange) bool { return e.covers(c) })
	}
	out := slices.DeleteFunc(failed, isExpected)
	for _, o := range order {
		cs := changes[o]
		slices.SortStableFunc(cs, func(a, b SensitivityChange) int { return cmp.Compare(b.Size, a.Size) })
		median := medianSize(cs)
		cs = slices.DeleteFunc(cs, isExpected)
		for _, c := range cs[:min(len(cs), reportedPerOutput)] {
			c.Median = median
			out = append(out, c)
		}
	}
	return out
}

// StaleExpected returns the entries for a target in completed that no step matches. An entry whose
// change outgrew MaxChange is not stale: the change is reported instead.
func StaleExpected(steps []SensitivityStep, expected []ExpectedChange, completed map[ScanTarget]bool) []ExpectedChange {
	changes := sensitivityChanges(steps)
	var stale []ExpectedChange
	for _, e := range expected {
		if completed[e.ScanTarget] && !slices.ContainsFunc(changes, e.sameChange) {
			stale = append(stale, e)
		}
	}
	return stale
}

func sensitivityChanges(steps []SensitivityStep) []SensitivityChange {
	var out []SensitivityChange
	for _, s := range steps {
		if s.Error != "" {
			out = append(out, SensitivityChange{StepID: s.StepID, Step: s.Step, Error: s.Error})
			continue
		}
		for _, name := range slices.Sorted(maps.Keys(s.Outputs)) {
			v := s.Outputs[name]
			if size := changeSize(v); size > 0 {
				out = append(out, SensitivityChange{StepID: s.StepID, Step: s.Step, Output: name, OutputValues: v, Size: size})
			}
		}
	}
	return out
}

// changeSize is 0 when the two values are the same float64, even if their decimal text differs.
func changeSize(v OutputValues) float64 {
	base, value := parseDecimal(v.Base), parseDecimal(v.Value)
	larger := max(math.Abs(base), math.Abs(value))
	if larger == 0 {
		return 0
	}
	if diff := math.Abs(value - base); !math.IsInf(diff, 0) {
		return diff / larger
	}
	return math.Abs(value/2-base/2) / (larger / 2)
}

// The protocol client has already rejected a number that does not parse.
func parseDecimal(s string) float64 {
	f, _ := strconv.ParseFloat(s, 64)
	return f
}

// medianSize takes changes sorted by size.
func medianSize(cs []SensitivityChange) float64 {
	mid := len(cs) / 2
	if len(cs)%2 == 1 {
		return cs[mid].Size
	}
	return (cs[mid-1].Size + cs[mid].Size) / 2
}
