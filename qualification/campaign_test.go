package qualification

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/hello-world-bfree/assure/internal/app"
	"github.com/hello-world-bfree/assure/schemas"
)

type campaignCrasher struct {
	target, path string
	// failed is what the test tool prints when the target itself fails, as opposed to a command that
	// could not run it.
	failed string
	// input finds the counterexample in the finding's detail, written as the test tool prints it.
	input *regexp.Regexp
}

var campaignCrashers = map[string]campaignCrasher{
	"go":         {"FuzzVerifyAcceptsItsChecksum", "p/checksum_test.go", "--- FAIL: FuzzVerifyAcceptsItsChecksum/", regexp.MustCompile(`(?m)^string\((".*")\)$`)},
	"python":     {"test_verify_accepts_its_checksum", "tests/qual/test_checksum_fuzz.py", "FAILED tests/qual/test_checksum_fuzz.py::test_verify_accepts_its_checksum", regexp.MustCompile(`(?m)^\s*(payload=.*),$`)},
	"typescript": {"checksum.fuzz.test.ts", "src/checksum.fuzz.test.ts", "Property failed after", regexp.MustCompile(`(Counterexample: \[.*\])`)},
}

func TestCampaignFindsWhatTheFixedSeedMisses(t *testing.T) {
	for _, lang := range languages() {
		t.Run(lang, func(t *testing.T) {
			want, ok := campaignCrashers[lang]
			if !ok {
				t.Fatalf("no campaign crasher named for %s", lang)
			}
			data, err := os.ReadFile(filepath.Join(lang, "campaign.txtar"))
			if err != nil {
				t.Fatal(err)
			}
			c, err := parseCase(lang, "campaign", data)
			if err != nil {
				t.Fatal(err)
			}
			if !gated {
				t.Skip("set ASSURE_QUALIFICATION=1 without -short to run campaigns")
			}
			p := prepareCase(t, c, filepath.Join(binDir, adapterName(lang)))
			rep, log := evaluatePrepared(t, p, nil)
			if !slices.ContainsFunc(rep.Objectives, func(o reportObjective) bool {
				return o.Objective == "VER-ROBUST-FUZZ" && o.Language == lang && o.Status == "pass"
			}) {
				t.Fatalf("VER-ROBUST-FUZZ does not pass, so a campaign has nothing to add. If the target failed, the HEAD seed now draws the bug: any edit to the case or its deps draws a new seed, and so does another head.msg\n%s", log)
			}
			last := fiveCampaigns(t, p, lang, want)
			// Last, because Go's command copies the corpus file into the tree.
			checkReproduces(t, p, last, want)
		})
	}
}

// fiveCampaigns returns the last campaign's crasher.
func fiveCampaigns(t *testing.T, p preparedCase, lang string, want campaignCrasher) app.AuditFinding {
	t.Helper()
	seeds := map[string]bool{}
	var last app.AuditFinding
	for i := range 5 {
		f, out := runCampaign(t, p)
		seeds[f.Campaign.Seed] = true
		if len(f.Findings) != 1 || len(f.Unaudited) != 0 {
			t.Fatalf("campaign %d: findings %+v, unaudited %+v, want one crasher\n%s", i+1, f.Findings, f.Unaudited, out)
		}
		last = f.Findings[0]
		got := campaignFinding{last.Kind, last.Language, last.Target, last.Path}
		if (got != campaignFinding{"crasher", lang, want.target, want.path}) || last.Reproduce == "" {
			t.Fatalf("campaign %d: finding %+v, want a %s crasher in target %s of %s with a reproduce command\n%s", i+1, last, lang, want.target, want.path, out)
		}
		if strings.Contains(last.Detail, "did not recur") {
			t.Errorf("campaign %d: the bug is deterministic, but its replay passed: %s", i+1, last.Detail)
		}
		for _, target := range f.Campaign.Targets[lang] {
			t.Logf("campaign %d: %s ran %d rounds in %.1fs", i+1, target.Name, target.Runs, target.Seconds)
		}
	}
	if len(seeds) != 5 {
		t.Errorf("5 campaigns used %d seeds; each must draw its own", len(seeds))
	}
	return last
}

type campaignFinding struct{ kind, language, target, path string }

func runCampaign(t *testing.T, p preparedCase) (app.AuditFindings, string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), p.tools["assure"], "fuzz", "--changed-from", p.base, "--budget", "30s")
	cmd.Dir = p.root
	cmd.Env = append(os.Environ(), "PATH="+p.path)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("assure fuzz: %v, want exit 0 whether or not it finds a crasher\n%s", err, out)
	}
	data, err := os.ReadFile(app.FuzzFindingsPath(filepath.Join(p.root, ".assure", "state")))
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if vs, err := schemas.Validate(schemas.AuditFindings, data); err != nil || len(vs) > 0 {
		t.Fatalf("findings invalid: %v %v\n%s", err, vs, data)
	}
	var f app.AuditFindings
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	if f.Campaign == nil {
		t.Fatalf("findings hold no campaign\n%s", data)
	}
	return f, string(out) + "\nfindings:\n" + string(data)
}

func checkReproduces(t *testing.T, p preparedCase, f app.AuditFinding, want campaignCrasher) {
	t.Helper()
	input := want.input.FindStringSubmatch(f.Detail)
	if input == nil {
		t.Fatalf("no counterexample matching %s in %q", want.input, f.Detail)
	}
	cmd := exec.CommandContext(t.Context(), "sh", "-c", f.Reproduce)
	cmd.Dir = p.root
	cmd.Env = append(os.Environ(), "PATH="+p.path)
	out, err := cmd.CombinedOutput()
	if _, ok := errors.AsType[*exec.ExitError](err); !ok || !bytes.Contains(out, []byte(want.failed)) || !bytes.Contains(out, []byte(input[1])) {
		t.Errorf("reproduce command %q: %v, want a failure whose output has %q and the reported input %s\n%s", f.Reproduce, err, want.failed, input[1], out)
	}
}
