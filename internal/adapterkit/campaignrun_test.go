package adapterkit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/hello-world-bfree/assure/internal/adapterproto"
	"github.com/hello-world-bfree/assure/schemas"
)

func TestNextRoundFillsAQuarterOfTheTimeLeft(t *testing.T) {
	duration := func(lo, hi time.Duration) *rapid.Generator[time.Duration] {
		return rapid.Map(rapid.Int64Range(int64(lo), int64(hi)), func(n int64) time.Duration { return time.Duration(n) })
	}
	rapid.Check(t, func(t *rapid.T) {
		inputs := rapid.IntRange(1, 1_000_000).Draw(t, "inputs")
		limit := rapid.OneOf(rapid.SampledFrom([]int{1, 50_000, math.MaxInt32}), rapid.IntRange(1, 1_000_000)).Draw(t, "limit")
		took := rapid.OneOf(rapid.Just(time.Duration(0)), duration(0, time.Millisecond), duration(0, 10*time.Minute)).Draw(t, "took")
		left := rapid.OneOf(rapid.Just(time.Duration(0)), duration(-time.Minute, time.Second), duration(0, time.Hour)).Draw(t, "left")
		if rapid.Bool().Draw(t, "between the limits") {
			// Independent draws nearly always end at one of the limits.
			took = max(took, time.Millisecond)
			left = time.Duration(4 * float64(took) / float64(inputs) * float64(rapid.IntRange(1, limit).Draw(t, "round")))
		}
		next := NextRound(inputs, limit, took, left)
		if next < 1 || next > limit {
			t.Fatalf("NextRound(%d, %d, %s, %s) = %d, outside [1, %d]", inputs, limit, took, left, next, limit)
		}
		// Rounds this short are mostly process startup, and their rate is not meaningful.
		if took < time.Millisecond {
			return
		}
		each := float64(took) / float64(inputs)
		quarter := float64(left) / 4
		if next < limit && float64(next+1)*each < quarter*(1-1e-6)-1 {
			t.Fatalf("NextRound(%d, %d, %s, %s) = %d, which leaves part of the quarter unused", inputs, limit, took, left, next)
		}
		if next > 1 && float64(next)*each > quarter*(1+1e-6) {
			t.Fatalf("NextRound(%d, %d, %s, %s) = %d, which needs more than a quarter of the time left", inputs, limit, took, left, next)
		}
	})
}

func TestReachesNeedsALineTheScopeHolds(t *testing.T) {
	path := rapid.SampledFrom([]string{"a.py", "b.py", "src/a.py"})
	rapid.Check(t, func(t *rapid.T) {
		target := CoveredTarget{Lines: rapid.MapOfN(path, rapid.SliceOfN(rapid.IntRange(1, 12), 0, 4), 0, 3).Draw(t, "lines")}
		var scope Scope
		inScope := map[string]map[int]bool{"a.py": {}, "b.py": {}, "src/a.py": {}}
		for range rapid.IntRange(0, 3).Draw(t, "entries") {
			e := ScopeEntry{Path: path.Draw(t, "path")}
			for range rapid.IntRange(0, 2).Draw(t, "ranges") {
				lo := rapid.IntRange(1, 12).Draw(t, "lo")
				hi := rapid.IntRange(lo, 12).Draw(t, "hi")
				e.Ranges = append(e.Ranges, [2]int{lo, hi})
				for l := lo; l <= hi; l++ {
					inScope[e.Path][l] = true
				}
			}
			if len(e.Ranges) == 0 {
				for l := 1; l <= 12; l++ {
					inScope[e.Path][l] = true
				}
			}
			scope = append(scope, e)
		}
		want := false
		for p, lines := range target.Lines {
			for _, l := range lines {
				want = want || inScope[p][l]
			}
		}
		if got := target.Reaches(scope); got != want {
			t.Fatalf("%v reaches %v: %v, want %v", target.Lines, scope, got, want)
		}
	})
}

func shell(t *testing.T, script string) *exec.Cmd {
	t.Helper()
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	return exec.CommandContext(t.Context(), sh, "-c", script)
}

func TestRunLogged(t *testing.T) {
	t.Parallel()
	const mib = 1 << 20
	for name, c := range map[string]struct {
		script string
		code   int
		check  func(out string) bool
	}{
		"success":      {"echo to stdout; echo to stderr >&2", 0, func(o string) bool { return o == "to stdout\nto stderr\n" }},
		"exit status":  {"echo why; exit 7", 7, func(o string) bool { return o == "why\n" }},
		"signal":       {"echo dying; kill -KILL $$", -1, func(o string) bool { return strings.HasPrefix(o, "dying\n") }},
		"terminated":   {"echo dying; kill -TERM $$", -1, func(o string) bool { return strings.HasPrefix(o, "dying\n") }},
		"no output":    {"exit 1", 1, func(o string) bool { return o == "" }},
		"long output":  {"head -c 1500000 /dev/zero | tr '\\0' x; echo verdict", 0, func(o string) bool { return len(o) == mib && strings.HasSuffix(o, "xverdict\n") }},
		"left behind":  {"echo first; sleep 8 & exit 3", 3, func(o string) bool { return o == "first\n" }},
		"exactly full": {"head -c 1048576 /dev/zero | tr '\\0' x", 0, func(o string) bool { return o == strings.Repeat("x", mib) }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			log := filepath.Join(t.TempDir(), "log")
			start := time.Now()
			res, err := RunLogged(t.Context(), shell(t, c.script), log)
			if err != nil || res.Code != c.code {
				t.Fatalf("code %d, %v; want %d", res.Code, err, c.code)
			}
			if took := time.Since(start); took > 6*time.Second {
				t.Errorf("returned after %s; a process the test left behind must not hold it up", took)
			}
			if out := string(res.Output); !c.check(out) {
				t.Errorf("output of %d bytes ending in %q", len(out), out[max(0, len(out)-40):])
			}
			if _, err := os.Stat(log); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the log file is still there (%v)", err)
			}
		})
	}
}

func TestRunLoggedReportsACommandThatDoesNotStart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if res, err := RunLogged(t.Context(), exec.CommandContext(t.Context(), filepath.Join(dir, "absent")), filepath.Join(dir, "log")); err == nil {
		t.Errorf("no error for a program that does not exist: %+v", res)
	}
	if res, err := RunLogged(t.Context(), shell(t, "exit 0"), filepath.Join(dir, "absent", "log")); err == nil {
		t.Errorf("no error for a log that cannot be written: %+v", res)
	}
}

// campaignArguments returns valid arguments and points the temporary directory at tmp, which is empty.
func campaignArguments(t *testing.T) (args []string, tmp string) {
	t.Helper()
	tmp = t.TempDir()
	t.Setenv("TMPDIR", tmp)
	scope := writeScope(t, t.TempDir(), scopeJSON(t, Scope{{Path: "a.py"}}))
	return []string{"--scope", scope, "--budget", "90s", "--seed", "18446744073709551615", "--out", "o", "--crashers", "c"}, tmp
}

func wantEmpty(t *testing.T, dir string) {
	t.Helper()
	if left, err := os.ReadDir(dir); err != nil || len(left) > 0 {
		t.Errorf("left %v in the temporary directory (%v)", left, err)
	}
}

func TestCampaignOpPrintsTheResponse(t *testing.T) {
	args, tmp := campaignArguments(t)
	want := EmptyCampaign()
	want.Targets = append(want.Targets, adapterproto.CampaignTarget{Name: "T", Path: "t.py", FoundBy: "coverage", Status: "ran", Runs: 1, Seconds: 2},
		adapterproto.CampaignTarget{Name: "s", Path: "s.py", FoundBy: "name", Status: "ran", Runs: 1, Kind: adapterproto.SensitivityTarget, StepsRun: 2, StepsDeclared: 4})
	want.Measurements = append(want.Measurements,
		adapterproto.Measurement{Target: "s", Path: "s.py", Point: "p", Input: "days", Step: "1", Direction: "up", Outputs: map[string]adapterproto.OutputChange{"fee": {Base: "0.10", Value: "12345678901234567890.1"}}},
		adapterproto.Measurement{Target: "s", Path: "s.py", Point: "p", Input: "days", Step: "1", Direction: "down", Error: "division by zero"})
	want.ToolVersions["go"] = "1"
	want.PinnedBy["go"] = "go.mod"
	before := time.Now()
	var stdout, stderr bytes.Buffer
	code := CampaignOp("the-adapter", func(ctx context.Context, ca CampaignArgs, dir string, deadline time.Time) (adapterproto.Campaign, error) {
		if left := deadline.Sub(before); left < 90*time.Second || left > 91*time.Second {
			t.Errorf("deadline %s after the start, want the budget of 90s", left)
		}
		if ca.Seed != math.MaxUint64 || ca.Budget != 90*time.Second || ca.Out != "o" || ca.Crashers != "c" || !reflect.DeepEqual(ca.Scope, Scope{{Path: "a.py"}}) {
			t.Errorf("arguments %+v", ca)
		}
		if filepath.Dir(dir) != tmp {
			t.Errorf("the campaign runs in %s, want a directory in %s", dir, tmp)
		}
		return want, errors.Join(ctx.Err(), os.WriteFile(filepath.Join(dir, "file"), nil, 0o644))
	}, args, &stdout, &stderr)
	if code != 0 || stderr.Len() > 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr.String())
	}
	if vs, err := schemas.Validate(schemas.AdapterCampaign, stdout.Bytes()); err != nil || len(vs) > 0 {
		t.Fatalf("invalid response: %v %v\n%s", err, vs, stdout.String())
	}
	var got adapterproto.Campaign
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("printed %+v, want %+v", got, want)
	}
	wantEmpty(t, tmp)
}

func TestCampaignOpFailures(t *testing.T) {
	args, tmp := campaignArguments(t)
	called := false
	op := func(args []string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := CampaignOp("the-adapter", func(_ context.Context, _ CampaignArgs, dir string, _ time.Time) (adapterproto.Campaign, error) {
			called = true
			if err := os.WriteFile(filepath.Join(dir, "file"), nil, 0o644); err != nil {
				t.Error(err)
			}
			return EmptyCampaign(), errors.New("the reason")
		}, args, &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
	if code, stdout, stderr := op(args[2:]); code != 2 || called || stdout != "" || !strings.HasPrefix(stderr, "the-adapter: campaign: ") || !strings.Contains(stderr, "scope") {
		t.Errorf("without --scope: exit %d, ran %v, stdout %q, stderr %q", code, called, stdout, stderr)
	}
	if code, stdout, stderr := op(args); code != 1 || !called || stdout != "" || stderr != "the-adapter: campaign: the reason\n" {
		t.Errorf("failing campaign: exit %d, ran %v, stdout %q, stderr %q", code, called, stdout, stderr)
	}
	wantEmpty(t, tmp)
	called = false
	t.Setenv("TMPDIR", filepath.Join(tmp, "absent"))
	if code, stdout, stderr := op(args); code != 1 || called || stdout != "" || stderr == "" {
		t.Errorf("without a temporary directory: exit %d, ran %v, stdout %q, stderr %q", code, called, stdout, stderr)
	}
}
