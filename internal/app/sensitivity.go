package app

import (
	"fmt"
	"strconv"

	"github.com/hello-world-bfree/assure/internal/adapterproto"
	"github.com/hello-world-bfree/assure/internal/core"
)

const (
	auditKindSensitivity = "sensitivity"
	stepUp               = "up"
)

func sensitivitySteps(ms []adapterproto.Measurement) []core.SensitivityStep {
	steps := make([]core.SensitivityStep, len(ms))
	for i, m := range ms {
		s := core.SensitivityStep{
			StepID: core.StepID{
				ScanTarget: core.ScanTarget{Path: m.Path, Target: m.Target},
				Point:      m.Point, Input: m.Input, Direction: m.Direction,
			},
			Step: m.Step, Error: m.Error, Outputs: map[string]core.OutputValues{},
		}
		for name, o := range m.Outputs {
			s.Outputs[name] = core.OutputValues{Base: o.Base, Value: o.Value}
		}
		steps[i] = s
	}
	return steps
}

func completedScans(ts []adapterproto.CampaignTarget) map[core.ScanTarget]bool {
	done := map[core.ScanTarget]bool{}
	for _, t := range ts {
		if t.Kind == adapterproto.SensitivityTarget && t.Status == auditRan && t.StepsRun == t.StepsDeclared {
			done[core.ScanTarget{Path: t.Path, Target: t.Name}] = true
		}
	}
	return done
}

func sensitivityFinding(lang string, c core.SensitivityChange) draftFinding {
	return draftFinding{
		AuditFinding: AuditFinding{
			Kind: auditKindSensitivity, Language: lang, Path: c.Path, Target: c.Target, Detail: sensitivityDetail(c),
			Sensitivity: &AuditSensitivity{
				Point: c.Point, Input: c.Input, Step: c.Step, Direction: c.Direction,
				Output: c.Output, Base: c.Base, Value: c.Value, Change: c.Size, MedianChange: c.Median, Error: c.Error,
			},
		},
		// The values are left out so that a jump keeps its ID when its size changes.
		content: c.Target + "\x00" + c.Point + "\x00" + c.Input + "\x00" + c.Direction + "\x00" + c.Output,
	}
}

func sensitivityDetail(c core.SensitivityChange) string {
	step := fmt.Sprintf("%s %s by %s at %s", stepVerb(c.Direction), c.Input, c.Step, c.Point)
	if c.Error != "" {
		return step + " fails: " + c.Error
	}
	return fmt.Sprintf("%s changes %s from %s to %s, a change of size %s; the median for %s is %s",
		step, c.Output, c.Base, c.Value, shortSize(c.Size), c.Output, shortSize(c.Median))
}

func stepVerb(direction string) string {
	if direction == stepUp {
		return "raising"
	}
	return "lowering"
}

func shortSize(f float64) string { return strconv.FormatFloat(f, 'g', 3, 64) }

// DescribeExpected names what an entry of the expected list says will happen.
func DescribeExpected(e core.ExpectedChange) string {
	effect := "changes " + e.Output
	if e.Fails {
		effect = "fails"
	}
	return fmt.Sprintf("%s %s: %s %s at %s %s", e.Path, e.Target, stepVerb(e.Direction), e.Input, e.Point, effect)
}
