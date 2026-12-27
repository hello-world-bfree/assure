package qualification

import (
	"cmp"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/hello-world-bfree/assure/internal/adapterproto"
	"github.com/hello-world-bfree/assure/internal/app"
)

// scanJump names a case's targets. Every case has the same calculation, points, and steps, so the jump at
// the wrong boundary is the same step in each.
type scanJump struct {
	target, path string
	// passes is the fuzz target or property that runs the wrong boundary and does not catch it.
	passes string
}

var scanJumps = map[string]scanJump{
	"go":         {"SensitivityAverageDailyBalance", "p/average_sensitivity_test.go", "FuzzLargerPaymentNeverRaisesTheAverage"},
	"python":     {"average_sensitivity.py", "src/qual/average_sensitivity.py", "test_a_larger_payment_never_raises_the_average"},
	"typescript": {"average.sensitivity.ts", "src/average.sensitivity.ts", "average.fuzz.test.ts"},
}

const (
	jumpOutput = "average"
	// jumpSteps is 2 base points, 2 inputs, and 2 directions.
	jumpSteps = 8
	// jumpOverMedian is how far the jump must stand out. By hand it is about 100 times the median.
	jumpOverMedian = 20
)

func TestSensitivityScanRanksTheWrongBoundaryFirst(t *testing.T) {
	for _, lang := range languages() {
		t.Run(lang, func(t *testing.T) {
			c, want := scanCase(t, lang)
			if !gated {
				t.Skip("set ASSURE_QUALIFICATION=1 without -short to run campaigns")
			}
			t.Parallel()
			p := prepareCase(t, c, filepath.Join(binDir, adapterName(lang)))
			rep, log := evaluatePrepared(t, p, nil)
			if ms := match(c.expect, rep); len(ms) > 0 {
				t.Fatalf("the case must pass assure evaluate, or a scan adds nothing: %q\n%s", ms, log)
			}
			// The case does not ignore .assure/state, so that a campaign that left files there would show.
			// The first evaluation leaves its own, which the second counts in changed_files.
			before, _ := evaluateJSON(t, p, nil)
			f, out := runCampaign(t, p)
			checkTargetsRan(t, f.Campaign.Targets[lang], want, out)
			checkJumpRankedFirst(t, f, lang, want, out)
			// assure evaluate writes no duration and gets a fixed --date, so nothing in the report may vary.
			if after, log := evaluateJSON(t, p, nil); string(after) != string(before) {
				t.Errorf("the campaign changed the assure evaluate report\nbefore:\n%s\nafter:\n%s\n%s", before, after, log)
			}
		})
	}
}

// scanCase skips a language that has neither a case nor a scanJumps entry, and fails one that has only one.
func scanCase(t *testing.T, lang string) (qcase, scanJump) {
	t.Helper()
	want, named := scanJumps[lang]
	data, err := os.ReadFile(filepath.Join(lang, "sensitivity.txtar"))
	missing := errors.Is(err, fs.ErrNotExist)
	switch {
	case missing && !named:
		t.Skipf("%s has no sensitivity case yet: add %s/sensitivity.txtar and a scanJumps entry", lang, lang)
	case err != nil:
		t.Fatal(err)
	case !named:
		t.Fatalf("%s/sensitivity.txtar has no scanJumps entry", lang)
	}
	c, err := parseCase(lang, "sensitivity", data)
	if err != nil {
		t.Fatal(err)
	}
	return c, want
}

func checkTargetsRan(t *testing.T, targets []adapterproto.CampaignTarget, want scanJump, out string) {
	t.Helper()
	ran := map[string]adapterproto.CampaignTarget{}
	for _, target := range targets {
		t.Logf("%s: %s after %.1fs", target.Name, target.Status, target.Seconds)
		if target.Status == "ran" {
			ran[target.Name] = target
		}
	}
	scan := ran[want.target]
	if scan.Kind != adapterproto.SensitivityTarget || scan.StepsRun != jumpSteps || scan.StepsDeclared != jumpSteps {
		t.Errorf("target %s: %+v, want a sensitivity target that ran all %d steps\n%s", want.target, scan, jumpSteps, out)
	}
	if fuzz, ok := ran[want.passes]; !ok || fuzz.Kind == adapterproto.SensitivityTarget {
		t.Errorf("%s did not run, so the campaign does not show that it misses the bug\n%s", want.passes, out)
	}
}

func checkJumpRankedFirst(t *testing.T, f app.AuditFindings, lang string, want scanJump, out string) {
	t.Helper()
	// Only the declaration has findings: a crasher would mean that the fuzz target catches the bug.
	if len(f.Findings) != 3 || len(f.Unaudited) != 0 {
		t.Fatalf("%d findings and %d unaudited, want the 3 largest changes to %s and nothing else\n%s", len(f.Findings), len(f.Unaudited), jumpOutput, out)
	}
	for i, got := range f.Findings {
		if got.Kind != "sensitivity" || got.Sensitivity == nil || got.Sensitivity.Output != jumpOutput {
			t.Fatalf("finding %d is %+v, want a change to %s\n%s", i+1, got, jumpOutput, out)
		}
	}
	// The file is in ID order. plugin/README.md tells the reader to sort by change.
	slices.SortStableFunc(f.Findings, func(a, b app.AuditFinding) int {
		return cmp.Compare(b.Sensitivity.Change, a.Sensitivity.Change)
	})
	for i, got := range f.Findings {
		t.Logf("%d: %s", i+1, got.Detail)
	}
	first, s := f.Findings[0], *f.Findings[0].Sensitivity
	if (campaignFinding{first.Kind, first.Language, first.Target, first.Path}) != (campaignFinding{"sensitivity", lang, want.target, want.path}) {
		t.Errorf("first finding %+v, want target %s of %s\n%s", first, want.target, want.path, out)
	}
	if s.Point != "last_day" || s.Input != "paid_on" || s.Step != "1" || s.Direction != "up" {
		t.Errorf("first finding is %s, want raising paid_on by 1 at last_day, where the extra day drops out\n%s", first.Detail, out)
	}
	if s.MedianChange <= 0 || s.Change < jumpOverMedian*s.MedianChange {
		t.Errorf("change %g with median %g, want at least %d times the median\n%s", s.Change, s.MedianChange, jumpOverMedian, out)
	}
}
