//go:build unix

package adapterkit

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/hello-world-bfree/assure/internal/adapterproto"
)

// drawScanText returns a result file whose scan has the given status.
func drawScanText(t *rapid.T, status string) string {
	whole := func(flaw int) string { return drawScan(t, flaw).text() }
	firstRuns := func(least, most int) string {
		d := drawScan(t, -1)
		d.runs = d.runs[:rapid.IntRange(least, min(most, len(d.runs))).Draw(t, "completed runs")]
		return d.text()
	}
	switch status {
	case "ran":
		return firstRuns(2, 100)
	case "failing":
		if rapid.Bool().Draw(t, "does not load") {
			return jsonLine(t, map[string]any{"error": "no module named fees"})
		}
		return whole(basePoint)
	}
	switch rapid.SampledFrom([]string{"malformed", "not repeatable", "cut off"}).Draw(t, "why not run") {
	case "malformed":
		header, _ := drawMalformed(t)
		return header
	case "not repeatable":
		return whole(rerun)
	}
	return firstRuns(0, 1)
}

// The client voids a whole response for one bad entry, so every report must pass its checks.
func TestClientAcceptsEveryReport(t *testing.T) {
	dir := t.TempDir()
	file, response := filepath.Join(dir, "results"), filepath.Join(dir, "response")
	writeFile(t, filepath.Join(dir, "assure-adapter-python"), "#!/bin/sh\nexec cat '"+response+"'\n")
	if err := os.Chmod(filepath.Join(dir, "assure-adapter-python"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+"/usr/bin:/bin")
	ctx := t.Context()
	rapid.Check(t, func(t *rapid.T) {
		c := EmptyCampaign()
		c.ToolVersions["python"] = "3.14.0"
		report := func(path, text, crash string) string {
			writeFile(t, file, text)
			s, err := ReadScan(file, path, scanName, false)
			if err != nil {
				t.Fatalf("ReadScan: %v, for\n%s", err, text)
			}
			if crash != "" {
				s.Crashed(path, scanName, crash)
			}
			target, measured := s.Report(adapterproto.CampaignTarget{Name: scanName, Path: path, FoundBy: "coverage", Seconds: 0.5})
			c.Targets, c.Measurements = append(c.Targets, target), append(c.Measurements, measured...)
			return target.Status
		}
		for _, status := range []string{"ran", "failing", "not-run"} {
			if got := report(status+"/fees_sensitivity.py", drawScanText(t, status), ""); got != status {
				t.Fatalf("status %s, want %s", got, status)
			}
		}
		text := drawScan(t, anyFlaw().Draw(t, "flaw")).text()
		report("crashed/fees_sensitivity.py", text[:drawCut(t, text)], strings.Repeat("signal: killed ", rapid.IntRange(1, 2000).Draw(t, "crash text length")))

		writeFile(t, response, jsonLine(t, campaignResponse{Protocol: 1, Campaign: c}))
		got, err := adapterproto.RunCampaign(ctx, dir, "python", adapterproto.CampaignRequest{Scope: "s", Budget: time.Second, Out: "o", Crashers: "c"})
		if err != nil {
			t.Fatalf("the client rejects the response: %v\n%+v", err, c)
		}
		if !reflect.DeepEqual(got, c) {
			t.Fatalf("the client read %+v, want %+v", got, c)
		}
	})
}
