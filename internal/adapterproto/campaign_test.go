//go:build unix

package adapterproto

import (
	"errors"
	"maps"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

const emptyCampaign = `{"protocol":0,"targets":[],"crashers":[],"tool_versions":{"go":"go1.27.5"},"pinned_by":{}}`

var campaignReq = CampaignRequest{Scope: "scope.json", Budget: time.Second, Seed: 1, Out: "out", Crashers: "crashers"}

func TestRunCampaignPassesArgumentsExactly(t *testing.T) {
	fakeAdapter(t, "go", `printf '%s\0' "$@" > args; echo '`+emptyCampaign+`'`)
	base := t.TempDir()
	arg := rapid.OneOf(
		rapid.StringMatching(`[a-z./]{1,12}`),
		rapid.StringMatching(`[-a-z '"$*;\\\n]{1,12}`),
	)
	rapid.Check(t, func(rt *rapid.T) {
		dir, err := os.MkdirTemp(base, "case")
		if err != nil {
			rt.Fatal(err)
		}
		req := CampaignRequest{
			Scope:         arg.Draw(rt, "scope"),
			Budget:        time.Duration(rapid.Int64Range(1, int64(24*time.Hour)).Draw(rt, "budget")),
			Seed:          rapid.OneOf(rapid.Uint64(), rapid.SampledFrom([]uint64{0, math.MaxUint64})).Draw(rt, "seed"),
			Out:           arg.Draw(rt, "out"),
			Crashers:      arg.Draw(rt, "crashers"),
			CoverageCache: rapid.OneOf(rapid.Just(""), arg).Draw(rt, "coverage cache"),
		}
		if _, err := RunCampaign(t.Context(), dir, "go", req); err != nil {
			rt.Fatalf("RunCampaign: %v", err)
		}
		data, err := os.ReadFile(filepath.Join(dir, "args"))
		if err != nil {
			rt.Fatalf("the adapter did not run in the given directory: %v", err)
		}
		got := strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
		want := []string{"campaign", "--scope", req.Scope, "--budget", "", "--seed", strconv.FormatUint(req.Seed, 10), "--out", req.Out, "--crashers", req.Crashers}
		if req.CoverageCache != "" {
			want = append(want, "--coverage-cache", req.CoverageCache)
		}
		if len(got) == len(want) {
			if d, err := time.ParseDuration(got[4]); err != nil || d != req.Budget {
				rt.Fatalf("--budget %q parses as %s, %v; want %s", got[4], d, err, req.Budget)
			}
			want[4] = got[4]
		}
		if !slices.Equal(got, want) {
			rt.Fatalf("adapter received %q, want %q", got, want)
		}
	})
}

func campaignBody(c Campaign) map[string]any {
	targets := []any{}
	for _, tg := range c.Targets {
		m := map[string]any{"name": tg.Name, "path": tg.Path, "found_by": tg.FoundBy, "status": tg.Status, "seconds": tg.Seconds, "runs": tg.Runs}
		if tg.Reason != "" {
			m["reason"] = tg.Reason
		}
		if tg.Inputs != nil {
			m["inputs"] = *tg.Inputs
		}
		targets = append(targets, m)
	}
	crashers := []any{}
	for _, cr := range c.Crashers {
		m := map[string]any{"target": cr.Target, "path": cr.Path, "counterexample": cr.Counterexample, "reproduce": cr.Reproduce, "reproduced": cr.Reproduced}
		for k, v := range map[string]string{"seed": cr.Seed, "file": cr.File, "note": cr.Note} {
			if v != "" {
				m[k] = v
			}
		}
		crashers = append(crashers, m)
	}
	body := map[string]any{"protocol": 0, "targets": targets, "crashers": crashers, "tool_versions": c.ToolVersions, "pinned_by": c.PinnedBy}
	if c.Untracked != nil {
		body["untracked"] = c.Untracked
	}
	if c.Environment != nil {
		body["environment"] = map[string]any{"message": c.Environment.Message}
	}
	return body
}

var targetGen = rapid.Custom(func(t *rapid.T) CampaignTarget {
	tg := CampaignTarget{
		Name:    rapid.SampledFrom([]string{"FuzzDecode", "TestRoundTrip", "FuzzEncode"}).Draw(t, "name"),
		Path:    rapid.SampledFrom([]string{"a/x_test.go", "b/x_test.go"}).Draw(t, "path"),
		FoundBy: rapid.SampledFrom([]string{"coverage", "name"}).Draw(t, "found_by"),
		Status:  rapid.SampledFrom([]string{"ran", "failing", "not-run"}).Draw(t, "status"),
		Seconds: rapid.Float64Range(0, 600).Draw(t, "seconds"),
	}
	if tg.Status != "ran" {
		tg.Reason = rapid.StringMatching(`[a-z ]{1,20}`).Draw(t, "reason")
		return tg
	}
	tg.Runs = rapid.IntRange(1, 500).Draw(t, "runs")
	if rapid.Bool().Draw(t, "counts inputs") {
		n := rapid.OneOf(rapid.Just(int64(0)), rapid.Int64Range(1, 1<<60)).Draw(t, "inputs")
		tg.Inputs = &n
	}
	return tg
})

func crasherFor(t *rapid.T, tg CampaignTarget) Crasher {
	return Crasher{
		Target:         tg.Name,
		Path:           tg.Path,
		Counterexample: rapid.StringMatching(`[ -~\n]{1,30}`).Draw(t, "counterexample"),
		Reproduce:      rapid.StringMatching(`[ -~]{1,30}`).Draw(t, "reproduce"),
		Reproduced:     rapid.Bool().Draw(t, "reproduced"),
		Seed:           rapid.SampledFrom([]string{"", "0", "18446744073709551615"}).Draw(t, "seed"),
		File:           rapid.SampledFrom([]string{"", "0a1b/771e938e"}).Draw(t, "file"),
		Note:           rapid.SampledFrom([]string{"", "did not recur"}).Draw(t, "note"),
	}
}

func targetKey(t CampaignTarget) string { return t.Path + " " + t.Name }

var campaignCase = rapid.Custom(func(t *rapid.T) Campaign {
	c := Campaign{
		Targets:      rapid.SliceOfNDistinct(targetGen, 0, 6, targetKey).Draw(t, "targets"),
		Crashers:     []Crasher{},
		ToolVersions: map[string]string{"go": "go1.27.5"},
		PinnedBy:     map[string]string{},
	}
	for _, tg := range c.Targets {
		if tg.Status == "ran" && rapid.Bool().Draw(t, "crashes") {
			c.Crashers = append(c.Crashers, crasherFor(t, tg))
		}
	}
	if rapid.Bool().Draw(t, "pinned") {
		c.PinnedBy["go"] = "mise.local.toml"
		if rapid.Bool().Draw(t, "untracked") {
			c.Untracked = []string{"go"}
		}
	}
	return c
})

func respondCampaign(rt *rapid.T, resp, dir string, c Campaign) (Campaign, error) {
	writeResponse(rt, resp, campaignBody(c))
	return runCampaign(rt.Context(), dir, "go", campaignReq, time.Minute)
}

func TestRunCampaignDecodesTheResponse(t *testing.T) {
	resp := respondingAdapter(t, "")
	dir := t.TempDir()
	rapid.Check(t, func(rt *rapid.T) {
		want := campaignCase.Draw(rt, "campaign")
		if rapid.Bool().Draw(rt, "environment") {
			want = Campaign{Targets: []CampaignTarget{}, Crashers: []Crasher{}, ToolVersions: map[string]string{}, PinnedBy: map[string]string{}, Environment: &Environment{Message: "go is not on PATH"}}
		}
		got, err := respondCampaign(rt, resp, dir, want)
		if err != nil {
			rt.Fatalf("valid response rejected: %v", err)
		}
		if !reflect.DeepEqual(got, want) {
			rt.Fatalf("decoded %+v, want %+v", got, want)
		}
	})
}

func TestRunCampaignRejectsInconsistentResponses(t *testing.T) {
	resp := respondingAdapter(t, "")
	dir := t.TempDir()
	ran := CampaignTarget{Name: "FuzzBad", Path: "a/x_test.go", FoundBy: "coverage", Status: "ran", Runs: 1}
	defects := map[string]struct {
		names string
		add   func(rt *rapid.T, c *Campaign)
	}{
		"duplicate target": {ran.Name, func(rt *rapid.T, c *Campaign) {
			again := ran
			if rapid.Bool().Draw(rt, "second is not-run") {
				again.Status, again.Reason, again.Runs = "not-run", "no share left", 0
			}
			c.Targets = append(c.Targets, rapid.Permutation([]CampaignTarget{ran, again}).Draw(rt, "duplicates")...)
		}},
		"crasher for a target that did not run": {ran.Name, func(rt *rapid.T, c *Campaign) {
			idle := ran
			idle.Status, idle.Reason, idle.Runs = rapid.SampledFrom([]string{"failing", "not-run"}).Draw(rt, "idle status"), "r", 0
			c.Targets = append(c.Targets, idle)
			c.Crashers = append(c.Crashers, crasherFor(rt, idle))
		}},
		"crasher for an unlisted target": {ran.Name, func(rt *rapid.T, c *Campaign) {
			if rapid.Bool().Draw(rt, "same name ran in another file") {
				other := ran
				other.Path = "b/x_test.go"
				c.Targets = append(c.Targets, other)
			}
			c.Crashers = append(c.Crashers, crasherFor(rt, ran))
		}},
		"second crasher for one target": {ran.Name, func(rt *rapid.T, c *Campaign) {
			c.Targets = append(c.Targets, ran)
			c.Crashers = append(c.Crashers, crasherFor(rt, ran), crasherFor(rt, ran))
		}},
		"pin without a version": {"gremlins", func(_ *rapid.T, c *Campaign) { c.PinnedBy["gremlins"] = "default" }},
		"untracked without a pin": {"gremlins", func(_ *rapid.T, c *Campaign) {
			c.ToolVersions["gremlins"] = "0.6.0"
			c.Untracked = append(c.Untracked, "gremlins")
		}},
	}
	for _, name := range slices.Sorted(maps.Keys(defects)) {
		t.Run(name, func(t *testing.T) {
			rapid.Check(t, func(rt *rapid.T) {
				c := campaignCase.Draw(rt, "campaign")
				defects[name].add(rt, &c)
				got, err := respondCampaign(rt, resp, dir, c)
				ae, ok := errors.AsType[*Error](err)
				if !ok || ae.Adapter != "assure-adapter-go" || ae.Sub != "campaign" || !strings.Contains(err.Error(), defects[name].names) {
					rt.Fatalf("got %+v, %v; want a rejection from assure-adapter-go campaign naming %s", got, err, defects[name].names)
				}
			})
		})
	}
}

func TestRunCampaignFailuresNameTheAdapter(t *testing.T) {
	cases := map[string]struct{ script, want string }{
		"non-zero exit":    {"echo adapter-broke >&2; exit 1", "adapter-broke"},
		"invalid response": {`echo '{"protocol":0,"targets":[]}'`, "violates the protocol"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			fakeAdapter(t, "go", c.script)
			_, err := runCampaign(t.Context(), t.TempDir(), "go", campaignReq, time.Minute)
			ae, ok := errors.AsType[*Error](err)
			if !ok || ae.Adapter != "assure-adapter-go" || ae.Sub != "campaign" || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v; want an error from assure-adapter-go campaign mentioning %q", err, c.want)
			}
		})
	}
}

// A negative budget brings the 60-second grace within a test's reach.
func TestRunCampaignKillsTheAdapterSixtySecondsAfterItsBudget(t *testing.T) {
	fakeAdapter(t, "go", "exec sleep 20")
	req := campaignReq
	req.Budget = -58 * time.Second
	start := time.Now()
	_, err := RunCampaign(t.Context(), t.TempDir(), "go", req)
	if took := time.Since(start); err == nil || took < 2*time.Second || took > 10*time.Second {
		t.Fatalf("a budget of %s ended after %s with %v; want a kill after 2s", req.Budget, took, err)
	}
}
