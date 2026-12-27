package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/hello-world-bfree/assure/internal/adapterproto"
	"github.com/hello-world-bfree/assure/internal/core"
	"github.com/hello-world-bfree/assure/schemas"
)

const (
	scanFile = "p/fees_sensitivity.xx"
	feeCap   = `- path: p/fees_sensitivity.xx
  target: fees
  point: at_cap
  input: amount
  direction: up
  output: fee
  max_change: 0.2
  rationale: The fee is capped at 500, so it stops growing here.
  approver: owner
`
)

func measured(input, value string) adapterproto.Measurement {
	return adapterproto.Measurement{
		Target: "fees", Path: scanFile, Point: "at_cap", Input: input, Step: "1", Direction: "up",
		Outputs: map[string]adapterproto.OutputChange{"fee": {Base: "100", Value: value}},
	}
}

func scanOf(declared int, ms ...adapterproto.Measurement) adapterproto.Campaign {
	tg := ran("fees", scanFile, 1)
	tg.Kind, tg.StepsRun, tg.StepsDeclared = "sensitivity", len(ms), declared
	return adapterproto.Campaign{Targets: []adapterproto.CampaignTarget{tg}, Measurements: ms}
}

func (f fuzzFixture) expect(entries string) {
	f.t.Helper()
	f.write(".assure/"+core.ExpectedSensitivityFile, entries)
}

func staleLines(lines []string) []string {
	var out []string
	for _, l := range lines {
		if strings.Contains(l, core.ExpectedSensitivityFile) {
			out = append(out, l)
		}
	}
	return out
}

func TestFuzzPrintsStepCountsOfSensitivityTargets(t *testing.T) {
	f := newFuzzFixture(t, "xx").enter()
	var ms []adapterproto.Measurement
	for i := range 150 {
		ms = append(ms, measured(fmt.Sprintf("input%d", i), "100"))
	}
	c := scanOf(400, ms...)
	red, idle := notRan("red", scanFile, "failing", "at_cap: no rate"), notRan("clock", scanFile, "not-run", "its outputs are not repeatable")
	red.Kind, idle.Kind = "sensitivity", "sensitivity"
	c.Targets = append(c.Targets, red, idle, ran("PropFine", "p/a_test.xx", 3))
	f.respond("xx", c)
	lines, _ := mustFuzz(t, 0, "p")
	for _, want := range []struct {
		target         adapterproto.CampaignTarget
		status, detail string
	}{
		{c.Targets[0], "ran", `\b150 of 400 steps\b`},
		{red, "failing", `^at_cap: no rate$`},
		{idle, "not-run", `^its outputs are not repeatable$`},
		{c.Targets[3], "ran", `\b3 runs\b`},
	} {
		got := targetLine(t, lines, "xx", want.target)
		if got[0] != want.status || !regexp.MustCompile(want.detail).MatchString(got[1]) || want.target.Kind == "" && strings.Contains(got[1], "step") {
			t.Errorf("%s: %q, want status %s and a detail matching %s", want.target.Name, got, want.status, want.detail)
		}
	}
	f.checkLastLine(lines, "1 finding")
}

func TestFuzzNamesStaleExpectedEntriesWithoutFailing(t *testing.T) {
	f := newFuzzFixture(t, "xx").enter()
	f.respond("xx", scanOf(1, measured("amount", "110")))
	fails := strings.NewReplacer("  output: fee\n  max_change: 0.2\n", "  fails: true\n", "direction: up", "direction: down")
	f.expect(feeCap + strings.Replace(feeCap, "at_cap", "month_end", 1) + fails.Replace(strings.Replace(feeCap, "at_cap", `"odd\n\tpoint"`, 1)))
	lines, _ := mustFuzz(t, 0, "p")
	stale := staleLines(lines)
	if len(stale) != 2 {
		t.Fatalf("%d lines name stale entries, want one for month_end and one for the odd point:\n%s", len(stale), strings.Join(lines, "\n"))
	}
	for i, parts := range [][]string{
		{scanFile, "fees", "month_end", "amount", "raising", "fee"},
		{scanFile, "fees", "odd point", "amount", "lowering", "fails"},
	} {
		for _, part := range append(parts, "matches nothing") {
			if !strings.Contains(stale[i], part) {
				t.Errorf("line %q lacks %q", stale[i], part)
			}
		}
	}
	f.checkLastLine(lines, "0 findings")

	f.respond("xx", scanOf(2, measured("amount", "110")))
	lines, _ = mustFuzz(t, 0, "p")
	if stale := staleLines(lines); len(stale) != 0 {
		t.Errorf("a scan that was cut off names stale entries: %q", stale)
	}
}

// userLevel moves the manifest out of the work tree and returns the directory that holds it.
func (f fuzzFixture) userLevel() string {
	f.t.Helper()
	home := f.t.TempDir()
	f.t.Setenv("HOME", home)
	f.t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	dir := filepath.Join(home, ".config", "assure", "repos", "github.com", "org", "repo")
	writeAt(f.t, filepath.Join(dir, core.ManifestName), fuzzManifest("xx"))
	if err := os.Remove(filepath.Join(f.root, core.ManifestName)); err != nil {
		f.t.Fatal(err)
	}
	f.git("remote", "add", "origin", "git@github.com:org/repo.git")
	f.commit("no manifest")
	return dir
}

func TestFuzzReadsExpectedChangesBesideTheManifestInUse(t *testing.T) {
	for name, configDirs := range map[string]func(fuzzFixture) (used, unused string){
		"in-repo manifest": func(f fuzzFixture) (string, string) { return filepath.Join(f.root, ".assure"), f.root },
		"user-level manifest": func(f fuzzFixture) (string, string) {
			return f.userLevel(), filepath.Join(f.root, ".assure")
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFuzzFixture(t, "xx").enter()
			used, unused := configDirs(f)
			f.respond("xx", scanOf(1, measured("amount", "85")))
			writeAt(t, filepath.Join(unused, core.ExpectedSensitivityFile), "not a list\n")
			lines, _ := mustFuzz(t, 0, "p")
			if last := lines[len(lines)-1]; !strings.HasPrefix(last, "fuzz: 1 finding ") {
				t.Fatalf("without an entry: %q, want 1 finding", last)
			}
			file := filepath.Join(used, core.ExpectedSensitivityFile)
			writeAt(t, file, feeCap)
			lines, _ = mustFuzz(t, 0, "p")
			if last := lines[len(lines)-1]; !strings.HasPrefix(last, "fuzz: 0 findings ") {
				t.Errorf("with an entry in %s: %q, want the change left out", file, last)
			}
			writeAt(t, file, feeCap+feeCap)
			f.forget("xx")
			if _, stderr := mustFuzz(t, 2, "p"); !strings.Contains(stderr, file+": line 10,") {
				t.Errorf("stderr %q, want it to give line 10 of %s, the second entry", stderr, file)
			}
			if n := f.campaigns(t, "xx"); n != 0 {
				t.Errorf("%d campaigns started despite the invalid file", n)
			}
		})
	}
}

func TestFuzzStopsAtAnInvalidExpectedFile(t *testing.T) {
	f := newFuzzFixture(t, "xx").enter()
	f.respond("xx", scanOf(1, measured("amount", "85")))
	mustFuzz(t, 0, "p")
	before, err := os.ReadFile(f.findingsPath())
	if err != nil {
		t.Fatal(err)
	}
	if vs, err := schemas.Validate(schemas.AuditFindings, before); err != nil || len(vs) > 0 {
		t.Fatalf("findings.json is invalid: %v %v", err, vs)
	}
	f.forget("xx")
	for name, c := range map[string]struct{ entries, line string }{
		"schema":       {feeCap + strings.Replace(feeCap, "max_change: 0.2", "max_change: 3", 1), "line 16"},
		"duplicate":    {feeCap + strings.Replace(feeCap, "max_change: 0.2", "max_change: 1", 1), "line 10"},
		"repeated key": {feeCap + "  approver: again\n", "line 10"},
		"syntax":       {feeCap + "- [\n", "line 10"},
		"no entry":     {"", ""},
	} {
		f.expect(c.entries)
		lines, stderr := mustFuzz(t, 2, "p")
		if !strings.Contains(stderr, filepath.Join(".assure", core.ExpectedSensitivityFile)) || !strings.Contains(stderr, c.line) {
			t.Errorf("%s: stderr %q, want it to name the file and %s", name, stderr, c.line)
		}
		if len(lines) != 1 || lines[0] != "" || f.campaigns(t, "xx") != 0 {
			t.Errorf("%s: %d campaigns and output %q, want neither", name, f.campaigns(t, "xx"), lines)
		}
	}
	if after, err := os.ReadFile(f.findingsPath()); err != nil || !bytes.Equal(before, after) {
		t.Errorf("an invalid file replaced the last campaign's findings (%v)", err)
	}
}

func TestEvaluateDoesNotReadTheExpectedSensitivityFile(t *testing.T) {
	f := newFuzzFixture(t, "xx").enter()
	f.write(".assure/waivers.yaml", envWaivers)
	f.write("p/a.xx", rewriteLines(30, 4, 6, "edit"))
	evaluate := func(entries string) (report []byte, output string) {
		t.Helper()
		f.expect(entries)
		code, stdout, stderr := assure("evaluate", "--changed-from", "HEAD", "--date", "2026-10-01")
		_, report = readReport(t, f.repo)
		return report, fmt.Sprint(code, stdout, stderr)
	}
	wantReport, wantOutput := evaluate(feeCap)
	gotReport, gotOutput := evaluate("- [\n")
	if !bytes.Equal(gotReport, wantReport) || gotOutput != wantOutput {
		t.Errorf("a broken file changed the verdict from\n%s%s\nto\n%s%s", wantOutput, wantReport, gotOutput, gotReport)
	}
}

func TestFuzzRunsALanguageWhoseAdapterLacksSensitivity(t *testing.T) {
	f := newFuzzFixture(t, "xx", "yy").enter()
	f.respond("xx", crashing("xx", "A"))
	f.adapter("yy", `,"campaign":true,"sensitivity":true`)
	yy := scanOf(1, measured("amount", "85"))
	yy.Targets[0].Path, yy.Measurements[0].Path = "p/fees_sensitivity.yy", "p/fees_sensitivity.yy"
	f.respond("yy", yy)
	check := func(describe string) {
		t.Helper()
		f.adapter("xx", describe)
		f.forget("xx")
		lines, _ := mustFuzz(t, 0, "p")
		if got := targetLine(t, lines, "xx", crashing("xx", "A").Targets[0]); got[0] != "crashed" || f.campaigns(t, "xx") != 1 {
			t.Errorf("describe%s: xx printed %q after %d campaigns, want its fuzz target run", describe, got, f.campaigns(t, "xx"))
		}
		f.checkLastLine(lines, "2 findings")
	}
	check(`,"campaign":true`)
	check(`,"campaign":true,"sensitivity":true`)
}
