//go:build unix

package app

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/hello-world-bfree/assure/internal/adapterkit"
	"github.com/hello-world-bfree/assure/internal/adapterproto"
	"github.com/hello-world-bfree/assure/internal/core"
	"github.com/hello-world-bfree/assure/schemas"
)

const fuzzAdapterScript = `#!/bin/sh
d='DIR'
case "$1" in
describe) printf '%s' '{"protocol":4,"languages":["LANG"],"claims":["**/*.LANG"],"patterns":{"test":["**/*_test.LANG"]},"objectives":{}CAMPAIGN}' ;;
campaign)
  shift
  printf '%s\n' "$*" >> "$d/log"
  while [ $# -gt 0 ]; do
    case "$1" in
    --scope) cp "$2" "$d/scope.json" ;;
    --crashers) crashers=$2 ;;
    --coverage-cache) cache=$2 ;;
    esac
    shift 2
  done
  if [ -f "$d/hook" ]; then . "$d/hook"; fi
  cat "$d/response" ;;
*) echo "assure-adapter-LANG: unexpected $*" >&2; exit 1 ;;
esac
`

var fuzzLangs = []string{"aa", "bb", "cc", "dd"}

type fuzzFixture struct {
	git  string
	root string
	bin  string
	m    *core.Manifest
}

func newFuzzFixture(t *testing.T, sub string) fuzzFixture {
	t.Helper()
	isolateGit(t)
	f := fuzzFixture{bin: t.TempDir()}
	t.Setenv("PATH", f.bin+string(os.PathListSeparator)+"/usr/bin:/bin")
	var err error
	if f.git, err = filepath.EvalSymlinks(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	f.root = filepath.Join(f.git, sub)
	putFile(t, f.root, core.ManifestName, "version: 0\ncatalog: v0\nlanguages: [aa, bb, cc, dd]\ndefault_level: B\ncomponents: []\n")
	putFile(t, f.root, "p/a.aa", "1\n2\n3\n")
	putFile(t, f.git, ".gitignore", "ignored/\n")
	auditGit(t, f.git, "init", "-q")
	commitFixture(t, f.git)
	if f.m, err = ManifestFor(f.root); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f fuzzFixture) dir(lang string) string { return filepath.Join(f.bin, lang+".d") }

func (f fuzzFixture) uninstall(t fataler, lang string) {
	t.Helper()
	for _, p := range []string{f.dir(lang), filepath.Join(f.bin, "assure-adapter-"+lang)} {
		if err := os.RemoveAll(p); err != nil {
			t.Fatalf("%v", err)
		}
	}
}

func (f fuzzFixture) script(t fataler, lang, campaign string) {
	t.Helper()
	body := strings.NewReplacer("DIR", f.dir(lang), "LANG", lang, "CAMPAIGN", campaign).Replace(fuzzAdapterScript)
	if err := os.WriteFile(filepath.Join(f.bin, "assure-adapter-"+lang), []byte(body), 0o755); err != nil {
		t.Fatalf("%v", err)
	}
}

func (f fuzzFixture) install(t fataler, lang, hook string, c adapterproto.Campaign) {
	t.Helper()
	f.uninstall(t, lang)
	f.script(t, lang, `,"campaign":true`)
	if hook != "" {
		putFile(t, f.dir(lang), "hook", hook+"\n")
	}
	c.Targets, c.Crashers, c.Measurements = orEmpty(c.Targets), orEmpty(c.Crashers), orEmpty(c.Measurements)
	if c.PinnedBy == nil {
		c.PinnedBy = map[string]string{}
	}
	raw, err := json.Marshal(struct {
		Protocol int `json:"protocol"`
		adapterproto.Campaign
	}{Protocol: 1, Campaign: c})
	if err != nil {
		t.Fatalf("%v", err)
	}
	putFile(t, f.dir(lang), "response", string(raw))
}

func quietCampaign(lang string) adapterproto.Campaign {
	return adapterproto.Campaign{ToolVersions: map[string]string{lang + "-tool": "1"}}
}

type campaignCall struct {
	budget time.Duration
	seed   string
	cache  string
	crash  string
}

func (f fuzzFixture) calls(t fataler, lang string) []campaignCall {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.dir(lang), "log"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatalf("%v", err)
	}
	var out []campaignCall
	for line := range strings.Lines(string(data)) {
		flags := map[string]string{}
		for i, w := 0, strings.Fields(line); i+1 < len(w); i += 2 {
			flags[w[i]] = w[i+1]
		}
		d, err := time.ParseDuration(flags["--budget"])
		if err != nil {
			t.Fatalf("%v", err)
		}
		out = append(out, campaignCall{budget: d, seed: flags["--seed"], cache: flags["--coverage-cache"], crash: flags["--crashers"]})
	}
	return out
}

func (f fuzzFixture) lastCall(t fataler, lang string) campaignCall {
	t.Helper()
	cs := f.calls(t, lang)
	if len(cs) == 0 {
		t.Fatalf("the %s adapter ran no campaign", lang)
	}
	return cs[len(cs)-1]
}

func fuzzScope(langs ...string) []ScopeFile {
	out := make([]ScopeFile, len(langs))
	for i, l := range langs {
		out[i] = ScopeFile{Path: "p/a." + l, Lang: l, Role: "source"}
	}
	return out
}

func request(budget time.Duration, langs ...string) FuzzRequest {
	return FuzzRequest{Args: []string{"p"}, Scope: fuzzScope(langs...), Budget: budget, Start: time.Now()}
}

func (f fuzzFixture) fuzz(t *testing.T, langs ...string) FuzzResult {
	t.Helper()
	res, err := Fuzz(t.Context(), f.m, request(time.Hour, langs...))
	if err != nil {
		t.Fatalf("Fuzz: %v", err)
	}
	return res
}

func (f fuzzFixture) findings(t fataler) AuditFindings {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.m.StateDir, "fuzz", "findings.json"))
	if err != nil {
		t.Fatalf("%v", err)
	}
	if vs, err := schemas.Validate(schemas.AuditFindings, data); err != nil || len(vs) > 0 {
		t.Fatalf("findings.json is invalid: %v %v", err, vs)
	}
	var got AuditFindings
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("%v", err)
	}
	return got
}

func unfuzzed(a AuditFindings) map[string]string {
	out := map[string]string{}
	for _, u := range a.Unaudited {
		out[u.Language] = u.Message
	}
	return out
}

func TestFuzzSplitsTheTimeLeftBetweenTheLanguagesThatCanRun(t *testing.T) {
	f := newFuzzFixture(t, "")
	const slack = 20 * time.Second
	rapid.Check(t, func(rt *rapid.T) {
		langs := rapid.SliceOfNDistinct(rapid.SampledFrom(fuzzLangs), 1, 4, rapid.ID[string]).Draw(rt, "languages")
		var able []string
		for _, l := range langs {
			switch rapid.SampledFrom([]string{"able", "able", "able", "unsupported", "missing"}).Draw(rt, l) {
			case "able":
				f.install(rt, l, "", quietCampaign(l))
				able = append(able, l)
			case "unsupported":
				f.uninstall(rt, l)
				f.script(rt, l, rapid.SampledFrom([]string{"", `,"campaign":false`}).Draw(rt, l+" describes"))
			default:
				f.uninstall(rt, l)
			}
		}
		slices.Sort(able)
		req := request(time.Duration(rapid.IntRange(4, 600).Draw(rt, "budget minutes"))*time.Minute, langs...)
		spent := time.Duration(rapid.IntRange(0, 90).Draw(rt, "percent spent before")) * req.Budget / 100
		req.Start = req.Start.Add(-spent)
		started := map[string]time.Duration{}
		var order []string
		req.Started = func(l string, share time.Duration) {
			started[l] = share
			order = append(order, l)
		}
		if _, err := Fuzz(rt.Context(), f.m, req); err != nil {
			rt.Fatalf("Fuzz: %v", err)
		}
		if !slices.Equal(order, able) {
			rt.Fatalf("campaigns started for %v, want %v once each", order, able)
		}
		// These adapters return at once, so each one leaves its whole share to the ones after it.
		for i, l := range able {
			want := (req.Budget - spent) / time.Duration(len(able)-i)
			got := f.calls(rt, l)
			if len(got) != 1 || got[0].budget > want || got[0].budget < want-slack || started[l] != got[0].budget {
				rt.Fatalf("%s got %+v and was announced with %s; want one campaign of %s", l, got, started[l], want)
			}
		}
		for l := range unfuzzed(f.findings(rt)) {
			if slices.Contains(able, l) {
				rt.Fatalf("%s is reported as not fuzzed", l)
			}
		}
	})
}

func TestFuzzTakesTheTimeALanguageUsedFromTheNext(t *testing.T) {
	f := newFuzzFixture(t, "")
	f.install(t, "aa", "sleep 0.3", quietCampaign("aa"))
	f.install(t, "bb", "", quietCampaign("bb"))
	const budget = 2 * time.Second
	res, err := Fuzz(t.Context(), f.m, request(budget, "aa", "bb"))
	if err != nil {
		t.Fatal(err)
	}
	if got := f.lastCall(t, "bb").budget; got > budget-300*time.Millisecond {
		t.Errorf("bb got %s of %s after aa ran for 300ms", got, budget)
	}
	if e := res.Languages[0].Elapsed; e < 300*time.Millisecond || e > budget {
		t.Errorf("aa ran for 300ms but its elapsed time is %s", e)
	}
}

func TestFuzzReportsALanguageLeftWithoutBudget(t *testing.T) {
	f := newFuzzFixture(t, "")
	f.install(t, "aa", "sleep 0.4", quietCampaign("aa"))
	f.install(t, "bb", "", quietCampaign("bb"))
	res, err := Fuzz(t.Context(), f.m, request(300*time.Millisecond, "aa", "bb"))
	if err != nil {
		t.Fatal(err)
	}
	got := unfuzzed(f.findings(t))
	if len(got) != 1 || !strings.Contains(got["bb"], "budget") || res.Languages[1].Reason == "" {
		t.Errorf("not fuzzed: %v, result %+v; want only bb, because the budget ran out", got, res.Languages)
	}
	if cs := f.calls(t, "bb"); len(cs) != 0 {
		t.Errorf("bb ran %+v with no budget left", cs)
	}
}

func TestFuzzHandsEachAdapterItsLanguagesScope(t *testing.T) {
	f := newFuzzFixture(t, "")
	rapid.Check(t, func(rt *rapid.T) {
		want := map[string]adapterkit.Scope{}
		req := request(time.Hour)
		for i := range rapid.IntRange(1, 6).Draw(rt, "files") {
			l := rapid.SampledFrom(fuzzLangs[:2]).Draw(rt, "language")
			sf := ScopeFile{Path: fmt.Sprintf("p/f%d.%s", i, l), Lang: l, Role: "source"}
			if rapid.Bool().Draw(rt, "ranged") {
				s := rapid.IntRange(1, 9).Draw(rt, "start")
				sf.Ranges = [][2]int{{s, s + rapid.IntRange(0, 9).Draw(rt, "length")}}
			}
			req.Scope = append(req.Scope, sf)
			want[l] = append(want[l], adapterkit.ScopeEntry{Path: sf.Path, Ranges: sf.Ranges})
		}
		for _, l := range fuzzLangs[:2] {
			f.install(rt, l, "", quietCampaign(l))
		}
		if _, err := Fuzz(rt.Context(), f.m, req); err != nil {
			rt.Fatalf("Fuzz: %v", err)
		}
		for l, w := range want {
			data, err := os.ReadFile(filepath.Join(f.dir(l), "scope.json"))
			var got adapterkit.Scope
			if err == nil {
				err = json.Unmarshal(data, &got)
			}
			if err != nil || !reflect.DeepEqual(got, w) {
				rt.Fatalf("%s got scope %+v, %v; want %+v", l, got, err, w)
			}
		}
	})
}

func TestFuzzDrawsAFreshSeedAndRecordsTheOneItPassed(t *testing.T) {
	f := newFuzzFixture(t, "")
	seen := map[string]bool{}
	for range 5 {
		for _, l := range fuzzLangs[:2] {
			f.install(t, l, "", quietCampaign(l))
		}
		f.fuzz(t, "aa", "bb")
		seed := f.findings(t).Campaign.Seed
		if a, b := f.lastCall(t, "aa").seed, f.lastCall(t, "bb").seed; a != seed || b != seed {
			t.Fatalf("adapters got seeds %s and %s, findings record %s", a, b, seed)
		}
		if _, err := strconv.ParseUint(seed, 10, 64); err != nil || seen[seed] {
			t.Fatalf("seed %s (%v) after %v; want a new 64-bit seed on one commit", seed, err, seen)
		}
		seen[seed] = true
	}
}

func (f fuzzFixture) head(t fataler) string { return auditGit(t, f.git, "rev-parse", "HEAD") }

func (f fuzzFixture) cacheDir(t fataler, lang string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.bin, "assure-adapter-"+lang))
	if err != nil {
		t.Fatalf("%v", err)
	}
	return filepath.Join(f.m.StateDir, "fuzz", "coverage", f.head(t), fmt.Sprintf("%x", sha256.Sum256(data)))
}

func present(t *testing.T, p string) bool {
	t.Helper()
	_, err := os.Stat(p)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return err == nil
}

const saveCoverage = `if [ -n "$cache" ]; then
  if [ -f "$cache/map" ]; then echo hit >> "$d/hits"; fi
  mkdir -p "$cache"; echo map > "$cache/map"
fi`

func TestFuzzReusesCoverageOfOneCleanCommitAndAdapter(t *testing.T) {
	for _, sub := range []string{"", "mod"} {
		t.Run("manifest in "+strconv.Quote(sub), func(t *testing.T) {
			f := newFuzzFixture(t, sub)
			f.install(t, "aa", saveCoverage, quietCampaign("aa"))
			putFile(t, f.git, "ignored/x", "1")
			first := f.cacheDir(t, "aa")
			for range 2 {
				f.fuzz(t, "aa")
				if got := f.lastCall(t, "aa").cache; got != first || !present(t, filepath.Join(got, "map")) {
					t.Fatalf("--coverage-cache %q, want %q, still holding what the adapter saved", got, first)
				}
			}
			f.script(t, "aa", `,"campaign":true,"reference":"aa"`)
			f.fuzz(t, "aa")
			if got := f.lastCall(t, "aa").cache; got == first || got != f.cacheDir(t, "aa") {
				t.Errorf("another adapter build got cache %q, want %q", got, f.cacheDir(t, "aa"))
			}
			auditGit(t, f.git, "commit", "-q", "--allow-empty", "-m", "next")
			f.fuzz(t, "aa")
			if got := f.lastCall(t, "aa").cache; got != f.cacheDir(t, "aa") || !present(t, got) {
				t.Errorf("after a commit the cache is %q, want %q", got, f.cacheDir(t, "aa"))
			}
			if present(t, filepath.Dir(first)) {
				t.Errorf("the coverage of the previous commit is still in %s", filepath.Dir(first))
			}
		})
	}
}

func TestFuzzOffersEachLanguageTheCoverageItSaved(t *testing.T) {
	f := newFuzzFixture(t, "")
	langs := fuzzLangs[:3]
	for _, l := range langs {
		f.install(t, l, saveCoverage, quietCampaign(l))
	}
	f.fuzz(t, langs...)
	f.fuzz(t, langs...)
	for _, l := range langs {
		if data, err := os.ReadFile(filepath.Join(f.dir(l), "hits")); err != nil || string(data) != "hit\n" {
			t.Errorf("%s found its saved coverage %q, %v; want it on the second campaign only", l, data, err)
		}
	}
}

func TestFuzzPassesNoCoverageCacheForUncommittedChanges(t *testing.T) {
	changes := map[string]func(*testing.T, fuzzFixture){
		"edit":           func(t *testing.T, f fuzzFixture) { putFile(t, f.root, "p/a.aa", "1\nx\n") },
		"untracked file": func(t *testing.T, f fuzzFixture) { putFile(t, f.root, "p/new.aa", "1\n") },
		"staged file": func(t *testing.T, f fuzzFixture) {
			putFile(t, f.root, "p/new.aa", "1\n")
			auditGit(t, f.git, "add", "-A")
		},
		"deleted file": func(t *testing.T, f fuzzFixture) {
			if err := os.Remove(filepath.Join(f.root, "p/a.aa")); err != nil {
				t.Fatal(err)
			}
		},
		"file above the manifest root": func(t *testing.T, f fuzzFixture) { putFile(t, f.git, "other/b.aa", "1\n") },
		"hidden by the user's config": func(t *testing.T, f fuzzFixture) {
			auditGit(t, f.git, "config", "status.showUntrackedFiles", "no")
			putFile(t, f.root, "p/new.aa", "1\n")
		},
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			f := newFuzzFixture(t, "mod")
			f.install(t, "aa", "", quietCampaign("aa"))
			f.fuzz(t, "aa")
			if f.lastCall(t, "aa").cache == "" || f.findings(t).Dirty {
				t.Fatal("the clean tree was not recognized")
			}
			change(t, f)
			f.fuzz(t, "aa")
			if got := f.lastCall(t, "aa").cache; got != "" || !f.findings(t).Dirty {
				t.Errorf("cache %q, dirty %v; want no cache and dirty findings", got, f.findings(t).Dirty)
			}
		})
	}
}

func TestFuzzDropsCoverageWhenTheTreeChangesDuringTheCampaign(t *testing.T) {
	const gitID = "git -c user.email=t@t -c user.name=t -c commit.gpgsign=false "
	changes := map[string]string{
		"edit":           "echo x >> p/a.aa",
		"untracked file": "echo x > p/new.aa",
		"commit":         gitID + "commit -q --allow-empty -m moved",
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			f := newFuzzFixture(t, "")
			f.install(t, "aa", saveCoverage+"\n"+change, quietCampaign("aa"))
			f.install(t, "bb", saveCoverage, quietCampaign("bb"))
			f.fuzz(t, "aa", "bb")
			cache := f.lastCall(t, "aa").cache
			if cache == "" || present(t, cache) {
				t.Errorf("cache %q: want it passed, then removed, since it may hold coverage of other code", cache)
			}
			if got := f.lastCall(t, "bb").cache; got != "" {
				t.Errorf("the next language got cache %q", got)
			}
			if got := unfuzzed(f.findings(t)); len(got) != 0 {
				t.Errorf("not fuzzed: %v; an edit during a campaign does not fail it", got)
			}
		})
	}
}

func ranTarget(name, path string) adapterproto.CampaignTarget {
	return adapterproto.CampaignTarget{Name: name, Path: path, FoundBy: "coverage", Status: "ran", Seconds: 1, Runs: 2}
}

func crashCampaign(lang string, cr adapterproto.Crasher) adapterproto.Campaign {
	c := quietCampaign(lang)
	c.Targets = []adapterproto.CampaignTarget{ranTarget(cr.Target, cr.Path)}
	c.Crashers = []adapterproto.Crasher{cr}
	return c
}

func TestFuzzKeepsEarlierCrashersAndTheAuditsFindings(t *testing.T) {
	f := newFuzzFixture(t, "")
	auditPath := AuditFindingsPath(f.m.StateDir)
	putFile(t, filepath.Dir(auditPath), filepath.Base(auditPath), "the audit's findings\n")
	cr := adapterproto.Crasher{Target: "FuzzA", Path: "p/a_test.aa", Counterexample: "x", Reproduce: "run", File: "h1/input"}
	f.install(t, "aa", `mkdir -p "$crashers/h1"; echo crash > "$crashers/h1/input"`, crashCampaign("aa", cr))
	f.fuzz(t, "aa")
	got := f.findings(t)
	if len(got.Findings) != 1 {
		t.Fatalf("findings %+v, want one crasher", got.Findings)
	}
	saved := got.Findings[0].InputFile
	f.install(t, "aa", "", quietCampaign("aa"))
	f.install(t, "bb", `mkdir -p "$crashers/h2" "$crashers/h3"`, quietCampaign("bb"))
	f.fuzz(t, "aa", "bb")
	if data, err := os.ReadFile(saved); err != nil || string(data) != "crash\n" {
		t.Errorf("%s holds %q, %v after a campaign that found nothing", saved, data, err)
	}
	if n := len(f.findings(t).Findings); n != 0 {
		t.Errorf("%d findings, want none: findings.json is about the last campaign", n)
	}
	if n, err := SavedCrashers(f.m.StateDir); err != nil || n != 3 {
		t.Errorf("SavedCrashers = %d, %v; want 3", n, err)
	}
	if data, err := os.ReadFile(auditPath); err != nil || string(data) != "the audit's findings\n" {
		t.Errorf("the audit's findings are now %q, %v", data, err)
	}
	if st := auditGit(t, f.git, "status", "--porcelain", "--ignored", "--", ".", ":(exclude).assure/state"); st != "" {
		t.Errorf("the campaigns changed the work tree:\n%s", st)
	}
}

func TestSavedCrashersIsZeroBeforeAnyCampaign(t *testing.T) {
	if n, err := SavedCrashers(t.TempDir()); n != 0 || err != nil {
		t.Fatalf("got %d, %v", n, err)
	}
}

const notRecurred = "did not recur on replay"

var fuzzText = rapid.StringMatching(`[A-Z0-9"\\<é]{1,12}`)

func drawTarget(t *rapid.T, i int, lang string) adapterproto.CampaignTarget {
	tg := ranTarget(fmt.Sprintf("Fuzz%d", i), fmt.Sprintf("p/%s_test.%s", rapid.SampledFrom([]string{"x", "y"}).Draw(t, "file"), lang))
	tg.FoundBy = rapid.SampledFrom([]string{"coverage", "name"}).Draw(t, "found by")
	tg.Status = rapid.SampledFrom([]string{"ran", "ran", "failing", "not-run"}).Draw(t, "status")
	if tg.Status != "ran" {
		tg.Runs, tg.Reason = 0, fuzzText.Draw(t, "reason")
	} else if rapid.Bool().Draw(t, "counts inputs") {
		n := rapid.Int64Range(0, 1<<60).Draw(t, "inputs")
		tg.Inputs = &n
	}
	return tg
}

func drawFuzzCampaign(t *rapid.T, lang string) adapterproto.Campaign {
	c := quietCampaign(lang)
	c.Targets = []adapterproto.CampaignTarget{}
	optional := func(label, v string) string { return rapid.SampledFrom([]string{"", v}).Draw(t, label) }
	for i := range rapid.IntRange(0, 4).Draw(t, lang+" targets") {
		tg := drawTarget(t, i, lang)
		c.Targets = append(c.Targets, tg)
		if tg.Status == "ran" && rapid.Bool().Draw(t, "crashes") {
			c.Crashers = append(c.Crashers, adapterproto.Crasher{
				Target: tg.Name, Path: tg.Path, Counterexample: fuzzText.Draw(t, "counterexample"), Reproduce: fuzzText.Draw(t, "command"),
				Reproduced: rapid.Bool().Draw(t, "reproduced"), Seed: optional("seed", "8812345"), File: optional("saved", "h/input"), Note: optional("note", "note: no artifact"),
			})
		}
	}
	return c
}

func checkCrasher(t *rapid.T, f fuzzFixture, lang string, c adapterproto.Crasher, all []AuditFinding) {
	i := slices.IndexFunc(all, func(a AuditFinding) bool {
		return a.Kind == "crasher" && a.Language == lang && a.Target == c.Target && a.Path == c.Path
	})
	if i < 0 {
		t.Fatalf("no crasher finding for %s %+v in %+v", lang, c, all)
	}
	got := all[i]
	file := ""
	if c.File != "" {
		file = filepath.Join(f.m.StateDir, "fuzz", "crashers", lang, c.File)
	}
	if got.Reproduce != c.Reproduce || got.InputFile != file {
		t.Fatalf("finding %+v, want command %q and input file %q", got, c.Reproduce, file)
	}
	for _, part := range []string{c.Counterexample, c.Note, c.Seed} {
		if !strings.Contains(got.Detail, part) {
			t.Fatalf("detail %q lacks %q", got.Detail, part)
		}
	}
	if strings.Contains(got.Detail, notRecurred) == c.Reproduced {
		t.Fatalf("detail %q, but reproduced is %v", got.Detail, c.Reproduced)
	}
}

func checkFailing(t *rapid.T, lang string, tg adapterproto.CampaignTarget, all []AuditFinding) {
	if !slices.ContainsFunc(all, func(a AuditFinding) bool {
		return a.Kind == "tests-failing" && a.Language == lang && strings.Contains(a.Detail, tg.Name+" in "+tg.Path) && strings.Contains(a.Detail, tg.Reason)
	}) {
		t.Fatalf("no tests-failing finding names %+v in %+v", tg, all)
	}
}

func checkUniqueIDs(t *rapid.T, all []AuditFinding) {
	ids := map[string]bool{}
	for _, a := range all {
		if ids[a.ID] {
			t.Fatalf("two findings share the ID %s: %+v", a.ID, all)
		}
		ids[a.ID] = true
	}
}

func checkCampaignFindings(t *rapid.T, f fuzzFixture, ran map[string]adapterproto.Campaign, got AuditFindings) {
	n := 0
	for lang, c := range ran {
		if !reflect.DeepEqual(got.Campaign.Targets[lang], c.Targets) {
			t.Fatalf("%s targets %+v, want %+v", lang, got.Campaign.Targets[lang], c.Targets)
		}
		for _, cr := range c.Crashers {
			checkCrasher(t, f, lang, cr, got.Findings)
			n++
		}
		for _, tg := range c.Targets {
			if tg.Status == "failing" {
				checkFailing(t, lang, tg, got.Findings)
				n++
			}
		}
	}
	if len(got.Findings) != n || len(got.Campaign.Targets) != len(ran) {
		t.Fatalf("%d findings and %d fuzzed languages, want %d and %d: %+v", len(got.Findings), len(got.Campaign.Targets), n, len(ran), got)
	}
	checkUniqueIDs(t, got.Findings)
}

// installKind sets up one language and returns the text its "not fuzzed" message must hold.
func (f fuzzFixture) installKind(t *rapid.T, lang string, ran map[string]adapterproto.Campaign) string {
	kind := rapid.SampledFrom([]string{"campaign", "campaign", "campaign", "environment", "unsupported", "missing", "exit"}).Draw(t, lang)
	switch kind {
	case "environment":
		c := quietCampaign(lang)
		c.Environment = &adapterproto.Environment{Message: lang + " tool is not on PATH"}
		f.install(t, lang, "", c)
		return c.Environment.Message
	case "unsupported":
		f.uninstall(t, lang)
		f.script(t, lang, "")
		return "does not support campaigns"
	case "missing":
		f.uninstall(t, lang)
		return "not found on PATH"
	case "exit":
		f.install(t, lang, "echo broke-"+lang+" >&2; exit 3", quietCampaign(lang))
		return "broke-" + lang
	}
	ran[lang] = drawFuzzCampaign(t, lang)
	f.install(t, lang, "", ran[lang])
	return ""
}

func checkHeader(t *rapid.T, f fuzzFixture, args []string, got AuditFindings) {
	if got.Commit != f.head(t) || got.Dirty || !slices.Equal(got.Scope, args) || got.Campaign.BudgetSeconds != 3600 {
		t.Fatalf("header %+v", got)
	}
}

func checkUnfuzzed(t *rapid.T, reasons map[string]string, got AuditFindings) {
	not := unfuzzed(got)
	if len(not) != len(reasons) {
		t.Fatalf("not fuzzed %v, want %v", not, reasons)
	}
	for l, r := range reasons {
		if !strings.Contains(not[l], r) || !strings.Contains(not[l], "assure-adapter-"+l) {
			t.Fatalf("%s: message %q, want it to name the adapter and %q", l, not[l], r)
		}
	}
}

func checkLanguageResult(t *rapid.T, lang, reason string, want adapterproto.Campaign, fl FuzzLanguage, versions map[string]string) {
	if fl.Lang != lang || (fl.Reason != "") != (reason != "") || len(fl.Targets) != len(want.Targets) || len(fl.Crashers) != len(want.Crashers) {
		t.Fatalf("result %+v, want %+v or reason %q", fl, want, reason)
	}
	if reason == "" && !maps.Equal(versions, want.ToolVersions) {
		t.Fatalf("%s tool versions %v, want %v", lang, versions, want.ToolVersions)
	}
}

func TestFuzzFindingsHoldWhatTheAdaptersReported(t *testing.T) {
	f := newFuzzFixture(t, "")
	rapid.Check(t, func(rt *rapid.T) {
		langs := fuzzLangs[:rapid.IntRange(1, 3).Draw(rt, "languages")]
		ran := map[string]adapterproto.Campaign{}
		reasons := map[string]string{}
		for _, l := range langs {
			if r := f.installKind(rt, l, ran); r != "" {
				reasons[l] = r
			}
		}
		req := request(time.Hour, langs...)
		req.Args = []string{"--changed-from", rapid.SampledFrom([]string{"HEAD", "main"}).Draw(rt, "ref")}
		res, err := Fuzz(rt.Context(), f.m, req)
		if err != nil {
			rt.Fatalf("Fuzz: %v", err)
		}
		got := f.findings(rt)
		checkHeader(rt, f, req.Args, got)
		checkCampaignFindings(rt, f, ran, got)
		if !slices.Equal(res.Findings, got.Findings) {
			rt.Fatalf("returned findings %+v differ from the file's %+v", res.Findings, got.Findings)
		}
		checkUnfuzzed(rt, reasons, got)
		if len(res.Languages) != len(langs) {
			rt.Fatalf("results for %+v, want %v", res.Languages, langs)
		}
		for i, l := range langs {
			checkLanguageResult(rt, l, reasons[l], ran[l], res.Languages[i], got.ToolVersions[l])
		}
	})
}

func TestFuzzFindingIDFollowsTheTargetAndCounterexample(t *testing.T) {
	f := newFuzzFixture(t, "")
	id := func(change func(*adapterproto.Crasher)) string {
		t.Helper()
		cr := adapterproto.Crasher{Target: "FuzzA", Path: "p/a_test.aa", Counterexample: "x", Reproduce: "run", Reproduced: true, Seed: "1", File: "h/1"}
		change(&cr)
		f.install(t, "aa", "", crashCampaign("aa", cr))
		f.fuzz(t, "aa")
		return f.findings(t).Findings[0].ID
	}
	base := id(func(*adapterproto.Crasher) {})
	if got := id(func(c *adapterproto.Crasher) {
		c.Seed, c.File, c.Note, c.Reproduce, c.Reproduced = "2", "h/2", "n", "other", false
	}); got != base {
		t.Errorf("the same counterexample found again has ID %s, first %s", got, base)
	}
	if got := id(func(c *adapterproto.Crasher) { c.Counterexample = "y" }); got == base {
		t.Error("another counterexample has the same ID")
	}
	if got := id(func(c *adapterproto.Crasher) { c.Target = "FuzzB" }); got == base {
		t.Error("another target has the same ID")
	}
}

func TestFuzzFailingTargetsIDDoesNotDependOnOtherTargets(t *testing.T) {
	f := newFuzzFixture(t, "")
	ids := func(names ...string) map[string]string {
		t.Helper()
		c := quietCampaign("aa")
		for _, n := range names {
			c.Targets = append(c.Targets, adapterproto.CampaignTarget{Name: n, Path: "p/a_test.aa", FoundBy: "coverage", Status: "failing", Reason: "red"})
		}
		f.install(t, "aa", "", c)
		f.fuzz(t, "aa")
		out := map[string]string{}
		for _, a := range f.findings(t).Findings {
			name, _, _ := strings.Cut(a.Detail, " in ")
			out[name] = a.ID
		}
		return out
	}
	alone, both := ids("FuzzB"), ids("FuzzA", "FuzzB")
	if len(both) != 2 || alone["FuzzB"] != both["FuzzB"] || both["FuzzA"] == both["FuzzB"] {
		t.Errorf("FuzzB alone has ID %v, beside FuzzA %v", alone, both)
	}
}

func (f fuzzFixture) seedFindings(t *testing.T) func() {
	t.Helper()
	putFile(t, f.m.StateDir, "fuzz/findings.json", "earlier\n")
	return func() {
		t.Helper()
		if data, err := os.ReadFile(FuzzFindingsPath(f.m.StateDir)); err != nil || string(data) != "earlier\n" {
			t.Errorf("the last campaign's findings are now %q, %v", data, err)
		}
	}
}

func TestFuzzInterruptedBeforeAnyLanguageFinishedKeepsTheLastFindings(t *testing.T) {
	f := newFuzzFixture(t, "")
	f.install(t, "aa", "exec sleep 5", quietCampaign("aa"))
	f.install(t, "bb", "", quietCampaign("bb"))
	kept := f.seedFindings(t)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Fuzz(ctx, f.m, request(time.Hour, "aa", "bb")); err == nil || !strings.Contains(err.Error(), "interrupted") {
		t.Errorf("cancelled before the start: %v", err)
	}
	if a, b := f.calls(t, "aa"), f.calls(t, "bb"); len(a)+len(b) != 0 {
		t.Errorf("adapters ran after the cancellation: %v %v", a, b)
	}
	kept()

	ctx, cancel = context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := Fuzz(ctx, f.m, request(time.Hour, "aa", "bb")); err == nil || !strings.Contains(err.Error(), "interrupted") {
		t.Errorf("cancelled during the first language: %v", err)
	}
	if took := time.Since(start); took > 4*time.Second {
		t.Errorf("the campaign ended %s after it was cancelled", took)
	}
	if b := f.calls(t, "bb"); len(b) != 0 {
		t.Errorf("bb ran after the cancellation: %v", b)
	}
	kept()
}

func TestFuzzInterruptedLaterKeepsWhatTheFinishedLanguagesFound(t *testing.T) {
	f := newFuzzFixture(t, "")
	cr := adapterproto.Crasher{Target: "FuzzA", Path: "p/a_test.aa", Counterexample: "x", Reproduce: "run", Reproduced: true}
	f.install(t, "aa", "", crashCampaign("aa", cr))
	f.install(t, "bb", "exec sleep 5", quietCampaign("bb"))
	f.install(t, "cc", "", quietCampaign("cc"))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req := request(time.Hour, "aa", "bb", "cc")
	var started []string
	req.Started = func(l string, _ time.Duration) {
		started = append(started, l)
		if l == "bb" {
			cancel()
		}
	}
	res, err := Fuzz(ctx, f.m, req)
	if err != nil {
		t.Fatal(err)
	}
	got := f.findings(t)
	if len(got.Findings) != 1 || got.Findings[0].Target != "FuzzA" || len(res.Findings) != 1 {
		t.Errorf("findings %+v, want aa's crasher", got.Findings)
	}
	not := unfuzzed(got)
	if len(not) != 2 || !strings.Contains(not["bb"], "interrupted") || !strings.Contains(not["cc"], "interrupted") {
		t.Errorf("not fuzzed: %v; want bb and cc, both interrupted", not)
	}
	if cs := f.calls(t, "cc"); len(cs) != 0 || !slices.Equal(started, []string{"aa", "bb"}) {
		t.Errorf("cc ran %v, announced %v; want it not started after the cancellation", cs, started)
	}
}
