package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/hello-world-bfree/assure/internal/adapterkit"
	"github.com/hello-world-bfree/assure/internal/adapterproto"
	"github.com/hello-world-bfree/assure/internal/app"
)

const nastyText = "line one\n\tline\ttwo\r\n\vline three\u2028line four"

type fuzzFixture struct {
	repo
	bin string
}

func fuzzManifest(langs ...string) string {
	return "version: 0\ncatalog: v0\nlanguages: [" + strings.Join(langs, ", ") + "]\ndefault_level: B\ncomponents: []\n"
}

// newFuzzFixture changes no process state, so parallel tests can use it.
func newFuzzFixture(t *testing.T, langs ...string) fuzzFixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := fuzzFixture{repo: repo{t, root}, bin: t.TempDir()}
	f.write("assurance.yaml", fuzzManifest(langs...))
	f.write(".gitignore", ".assure/state/\nignored.xx\n")
	f.write("README.md", "readme\n")
	for _, lang := range langs {
		f.write("p/a."+lang, numbered(30))
		f.write("p/a_test."+lang, numbered(5))
		f.write("q/b."+lang, numbered(30))
		f.adapter(lang, `,"campaign":true`)
		f.respond(lang, passing(lang))
	}
	f.git("init", "-q", "-b", "main")
	f.commit("base")
	return f
}

func (f fuzzFixture) commit(msg string) {
	f.t.Helper()
	f.git("add", "-A")
	f.git("-c", "commit.gpgsign=false", "commit", "-qm", msg)
}

func (f fuzzFixture) path() string { return f.bin + string(os.PathListSeparator) + "/usr/bin:/bin" }

func (f fuzzFixture) enter() fuzzFixture {
	f.t.Helper()
	f.t.Chdir(f.root)
	f.t.Setenv("PATH", f.path())
	f.t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	f.t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	return f
}

func (f fuzzFixture) file(lang, name string) string {
	return filepath.Join(f.bin, lang+".d", name)
}

// adapter installs a fake adapter. describe is extra JSON in its describe response, and is part of
// the script so that changing it invalidates the describe cache.
func (f fuzzFixture) adapter(lang, describe string) {
	f.t.Helper()
	script := `#!/bin/sh
d='` + filepath.Join(f.bin, lang+".d") + `'
case "$1" in
describe) printf '%s' '{"protocol":4,"languages":["` + lang + `"],"claims":["**/*.` + lang + `"],"patterns":{"test":["**/*_test.` + lang + `"]},"objectives":{"VER-TESTS-PASS":{"tool":"t","fast":true}}` + describe + `}' ;;
classify)
  shift
  if [ -e "$d/classify.sh" ]; then . "$d/classify.sh"; fi
  printf '{"protocol":0,"files":['
  sep=
  for p in "$@"; do
    case "$p" in
    *_test.` + lang + `) printf '%s{"path":"%s","language":"` + lang + `","role":"test"}' "$sep" "$p"; sep=, ;;
    *.` + lang + `) printf '%s{"path":"%s","language":"` + lang + `","role":"source"}' "$sep" "$p"; sep=, ;;
    esac
  done
  printf ']}' ;;
campaign)
  shift
  echo "$*" >> "$d/log"
  while [ $# -gt 1 ]; do
    case "$1" in
    --scope) cp "$2" "$d/scope.json" ;;
    --budget) printf '%s' "$2" > "$d/budget" ;;
    --crashers) crashers=$2 ;;
    esac
    shift 2
  done
  if [ -e "$d/campaign.sh" ]; then . "$d/campaign.sh"; fi
  cat "$d/campaign.json" ;;
run)
  mkdir -p "$6"
  printf '%s' '` + greenJUnit + `' > "$6/ev"
  printf '%s' '` + testsRun + `' ;;
*) echo "unexpected $*" >&2; exit 1 ;;
esac
`
	writeAt(f.t, filepath.Join(f.bin, "assure-adapter-"+lang), script)
	if err := os.Chmod(filepath.Join(f.bin, "assure-adapter-"+lang), 0o755); err != nil {
		f.t.Fatal(err)
	}
}

func (f fuzzFixture) respond(lang string, c adapterproto.Campaign) {
	f.t.Helper()
	resp := map[string]any{"protocol": 1, "targets": c.Targets, "crashers": c.Crashers, "measurements": c.Measurements, "tool_versions": map[string]string{"t": "1"}, "pinned_by": map[string]string{}}
	if c.Targets == nil {
		resp["targets"] = []string{}
	}
	if c.Crashers == nil {
		resp["crashers"] = []string{}
	}
	if c.Measurements == nil {
		resp["measurements"] = []string{}
	}
	if c.Environment != nil {
		resp["environment"] = c.Environment
	}
	data, err := json.Marshal(resp)
	if err != nil {
		f.t.Fatal(err)
	}
	writeAt(f.t, f.file(lang, "campaign.json"), string(data))
}

func (f fuzzFixture) forget(langs ...string) {
	f.t.Helper()
	for _, lang := range langs {
		for _, name := range []string{"log", "scope.json", "budget"} {
			if err := os.RemoveAll(f.file(lang, name)); err != nil {
				f.t.Fatal(err)
			}
		}
	}
}

func (f fuzzFixture) campaigns(t fataler, lang string) int {
	t.Helper()
	data, err := os.ReadFile(f.file(lang, "log"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("%v", err)
	}
	return bytes.Count(data, []byte("\n"))
}

func (f fuzzFixture) scope(lang string) adapterkit.Scope {
	f.t.Helper()
	s, err := adapterkit.ReadScope(f.file(lang, "scope.json"))
	if err != nil {
		f.t.Fatalf("the %s adapter's campaign got no readable scope: %v", lang, err)
	}
	return s
}

func (f fuzzFixture) budget(lang string) time.Duration {
	f.t.Helper()
	data, err := os.ReadFile(f.file(lang, "budget"))
	if err != nil {
		f.t.Fatalf("no %s campaign ran: %v", lang, err)
	}
	d, err := time.ParseDuration(string(data))
	if err != nil {
		f.t.Fatal(err)
	}
	return d
}

func (f fuzzFixture) findingsPath() string {
	return app.FuzzFindingsPath(filepath.Join(f.root, ".assure", "state"))
}

func (f fuzzFixture) findings() []app.AuditFinding {
	f.t.Helper()
	data, err := os.ReadFile(f.findingsPath())
	if err != nil {
		f.t.Fatal(err)
	}
	var got app.AuditFindings
	if err := json.Unmarshal(data, &got); err != nil {
		f.t.Fatal(err)
	}
	return got.Findings
}

// mustFuzz checks the exit status and returns the lines of stdout.
func mustFuzz(t *testing.T, want int, args ...string) (lines []string, stderr string) {
	t.Helper()
	code, stdout, stderr := assure(append([]string{"fuzz"}, args...)...)
	if code != want {
		t.Fatalf("assure fuzz %q: exit %d, want %d\nstdout:\n%s\nstderr:\n%s", args, code, want, stdout, stderr)
	}
	return strings.Split(strings.TrimSuffix(stdout, "\n"), "\n"), stderr
}

func ran(name, path string, runs int) adapterproto.CampaignTarget {
	return adapterproto.CampaignTarget{Name: name, Path: path, FoundBy: "coverage", Status: "ran", Seconds: 1.5, Runs: runs}
}

func notRan(name, path, status, reason string) adapterproto.CampaignTarget {
	return adapterproto.CampaignTarget{Name: name, Path: path, FoundBy: "coverage", Status: status, Reason: reason}
}

func crash(t adapterproto.CampaignTarget) adapterproto.Crasher {
	return adapterproto.Crasher{Target: t.Name, Path: t.Path, Counterexample: "input " + t.Name, Reproduce: "replay " + t.Name, Reproduced: true}
}

func passing(lang string) adapterproto.Campaign {
	return adapterproto.Campaign{Targets: []adapterproto.CampaignTarget{ran("PropFine", "p/a_test."+lang, 3)}}
}

func crashing(lang string, names ...string) adapterproto.Campaign {
	var c adapterproto.Campaign
	for _, n := range names {
		tg := ran(n, "p/a_test."+lang, 1)
		c.Targets = append(c.Targets, tg)
		c.Crashers = append(c.Crashers, crash(tg))
	}
	return c
}

func flat(s string) string { return strings.Join(strings.Fields(s), " ") }

// targetLine returns the fields after the name on the one line for a target.
func targetLine(t *testing.T, lines []string, lang string, tg adapterproto.CampaignTarget) []string {
	t.Helper()
	prefix := strings.Join([]string{lang, tg.Path, flat(tg.Name)}, "\t") + "\t"
	var got []string
	for _, l := range lines {
		if strings.HasPrefix(l, prefix) {
			got = append(got, l)
		}
	}
	if len(got) != 1 {
		t.Fatalf("%d lines start %q, want one line per target:\n%s", len(got), prefix, strings.Join(lines, "\n"))
	}
	fields := strings.Split(strings.TrimPrefix(got[0], prefix), "\t")
	if len(fields) != 2 {
		t.Fatalf("line %q has %d fields after the name, want the status and one detail", got[0], len(fields))
	}
	return fields
}

func (f fuzzFixture) checkLastLine(lines []string, count string) {
	f.t.Helper()
	last := lines[len(lines)-1]
	if !strings.HasPrefix(last, "fuzz: "+count+" ") || !strings.HasSuffix(last, " "+f.findingsPath()) {
		f.t.Errorf("last line %q; want it to count %q and end with %s", last, count, f.findingsPath())
	}
}

func TestFuzzIsListedInHelp(t *testing.T) {
	_, help, _ := assure("help")
	if !regexp.MustCompile(`(?m)^  fuzz +\S`).MatchString(help) {
		t.Fatalf("usage does not list fuzz:\n%s", help)
	}
}

func TestFuzzAcceptsFlagsAroundScopeArguments(t *testing.T) {
	f := newFuzzFixture(t, "xx").enter()
	f.write("-dash.xx", numbered(4))
	named := adapterkit.Scope{{Path: "p/a.xx"}, {Path: "q/b.xx", Ranges: [][2]int{{2, 4}}}}
	withDash := append(adapterkit.Scope{{Path: "-dash.xx"}}, named...)
	cases := []struct {
		args string
		want adapterkit.Scope
	}{
		{"--budget 2m p/a.xx q/b.xx:2-4", named},
		{"p/a.xx --budget 2m q/b.xx:2-4", named},
		{"p/a.xx q/b.xx:2-4 --budget 2m", named},
		{"p/a.xx q/b.xx:2-4 --budget=2m", named},
		{"--budget 9m p/a.xx --budget 2m q/b.xx:2-4", named},
		{"--budget 2m -- p/a.xx q/b.xx:2-4", named},
		{"p/a.xx --budget 2m -- q/b.xx:2-4", named},
		{"p/a.xx q/b.xx:2-4 --budget 2m --", named},
		{"--budget 2m -- -dash.xx p/a.xx q/b.xx:2-4", withDash},
		{"p/a.xx --budget 2m -- q/b.xx:2-4 -dash.xx", withDash},
	}
	for _, c := range cases {
		f.forget("xx")
		mustFuzz(t, 0, strings.Fields(c.args)...)
		if got := f.scope("xx"); !reflect.DeepEqual(got, c.want) {
			t.Errorf("fuzz %s: scope %v, want %v", c.args, got, c.want)
		}
		if b := f.budget("xx"); b > 2*time.Minute || b < 90*time.Second {
			t.Errorf("fuzz %s: the adapter got a budget of %s, want just under 2m", c.args, b)
		}
	}
}

func TestFuzzUsageErrorsExitTwoWithoutACampaign(t *testing.T) {
	f := newFuzzFixture(t, "xx").enter()
	f.write("p/a.xx", "changed\n")
	mustFuzz(t, 0, "p/a.xx")
	before, err := os.ReadFile(f.findingsPath())
	if err != nil {
		t.Fatal(err)
	}
	f.forget("xx")
	cases := map[string][]string{
		"zero budget":                    {"--budget", "0"},
		"zero budget with a unit":        {"--budget", "0s"},
		"negative budget":                {"--budget", "-5s"},
		"negative budget, joined":        {"--budget=-1ns"},
		"budget without a unit":          {"--budget", "5"},
		"budget that is a word":          {"--budget", "soon"},
		"empty budget":                   {"--budget", ""},
		"budget past the largest":        {"--budget", "9999999h"},
		"budget without a value":         {"p/a.xx", "--budget"},
		"last budget wins":               {"--budget", "2m", "p/a.xx", "--budget", "0"},
		"bad budget after the scope":     {"p/a.xx", "--budget", "0"},
		"scope and --changed-from":       {"p/a.xx", "--changed-from", "HEAD"},
		"--changed-from and scope":       {"--changed-from", "HEAD", "p/a.xx"},
		"scope and --merge-base-with":    {"p/a.xx", "--merge-base-with", "HEAD"},
		"--merge-base-with, --, scope":   {"--merge-base-with", "HEAD", "--", "p/a.xx"},
		"scope and an empty ref":         {"p/a.xx", "--changed-from", ""},
		"both base refs":                 {"--changed-from", "HEAD", "--merge-base-with", "HEAD"},
		"empty --changed-from":           {"--changed-from", ""},
		"empty --merge-base-with":        {"--merge-base-with="},
		"one empty base ref of two":      {"--changed-from", "", "--merge-base-with", "HEAD"},
		"unknown --changed-from":         {"--changed-from", "no-such-ref"},
		"unknown --merge-base-with":      {"--merge-base-with", "no-such-ref"},
		"--changed-from like an option":  {"--changed-from=--all"},
		"unknown flag":                   {"--seed", "1"},
		"unknown flag after the scope":   {"p/a.xx", "--seed", "1"},
		"absent file":                    {"p/none.xx"},
		"range past the end of the file": {"p/a.xx:1-900"},
		"file of no language":            {"README.md"},
		"empty scope argument":           {""},
		"flag after --":                  {"p/a.xx", "--", "--budget", "2m"},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			lines, stderr := mustFuzz(t, 2, args...)
			if strings.TrimSpace(stderr) == "" {
				t.Error("a usage error printed nothing on stderr")
			}
			if len(lines) != 1 || lines[0] != "" {
				t.Errorf("a usage error printed %q on stdout", lines)
			}
			if n := f.campaigns(t, "xx"); n != 0 {
				t.Errorf("%d campaigns started", n)
			}
		})
	}
	if after, err := os.ReadFile(f.findingsPath()); err != nil || !bytes.Equal(before, after) {
		t.Errorf("usage errors replaced the last campaign's findings (%v)", err)
	}
}

func TestFuzzRejectsABadBudgetWhereverItStands(t *testing.T) {
	f := newFuzzFixture(t, "xx").enter()
	rapid.Check(t, func(t *rapid.T) {
		args := rapid.SliceOfN(rapid.SampledFrom([]string{"p/a.xx", "q/b.xx", "p", "**/*.xx"}), 0, 4).Draw(t, "scope")
		bad := rapid.OneOf(
			rapid.SampledFrom([]string{"0", "-0", "0h0m0s", "+0s", "NaN", "5 m", "1h-", " 5m"}),
			rapid.Map(rapid.Int64Range(-1<<62, 0), func(n int64) string { return time.Duration(n).String() }),
			rapid.StringMatching(`[1-9][0-9]{0,5}`),
			rapid.StringMatching(`[a-z]{1,6}`),
		).Draw(t, "budget")
		flag := []string{"--budget", bad}
		if rapid.Bool().Draw(t, "joined") {
			flag = []string{"-budget=" + bad}
		}
		args = slices.Insert(args, rapid.IntRange(0, len(args)).Draw(t, "position"), flag...)
		code, _, stderr := assure(append([]string{"fuzz"}, args...)...)
		if code != 2 || !strings.Contains(stderr, "usage: assure fuzz") || f.campaigns(t, "xx") != 0 {
			t.Fatalf("fuzz %q: exit %d, %d campaigns, stderr %q; want exit 2, a usage line and no campaign", args, code, f.campaigns(t, "xx"), stderr)
		}
	})
}

func TestFuzzWithoutAManifestExitsTwo(t *testing.T) {
	f := newFuzzFixture(t, "xx").enter()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	for name, manifest := range map[string]string{"absent": "", "invalid": "version: [\n"} {
		if err := os.RemoveAll(filepath.Join(f.root, "assurance.yaml")); err != nil {
			t.Fatal(err)
		}
		if manifest != "" {
			f.write("assurance.yaml", manifest)
		}
		if _, stderr := mustFuzz(t, 2, "p/a.xx"); !strings.Contains(stderr, "assurance.yaml") {
			t.Errorf("%s manifest: stderr %q does not name assurance.yaml", name, stderr)
		}
		if f.campaigns(t, "xx") != 0 {
			t.Errorf("%s manifest: a campaign started", name)
		}
	}
}

func TestFuzzNamedFileIsTheWholeFile(t *testing.T) {
	f := newFuzzFixture(t, "xx").enter()
	f.write("q/b.xx", "changed\n")
	want := adapterkit.Scope{{Path: "p/a.xx"}}
	mustFuzz(t, 0, "p/a.xx")
	if got := f.scope("xx"); !reflect.DeepEqual(got, want) {
		t.Errorf("scope %v, want every line of p/a.xx and nothing else", got)
	}
	f.forget("xx")
	t.Chdir(filepath.Join(f.root, "p"))
	mustFuzz(t, 0, "a.xx")
	if got := f.scope("xx"); !reflect.DeepEqual(got, want) {
		t.Errorf("scope %v from inside p/, want p/a.xx", got)
	}
}

func rewriteLines(n, start, end int, with string) string {
	lines := strings.Split(numbered(n), "\n")
	for i := start; i <= end; i++ {
		lines[i-1] = fmt.Sprintf("%s %d", with, i)
	}
	return strings.Join(lines, "\n")
}

func TestFuzzChangedScope(t *testing.T) {
	f := newFuzzFixture(t, "xx").enter()
	f.git("checkout", "-qb", "topic")
	f.write("p/a.xx", rewriteLines(30, 3, 4, "first"))
	f.commit("one")
	f.write("q/b.xx", rewriteLines(30, 7, 9, "second"))
	f.commit("two")
	f.git("checkout", "-q", "main")
	f.write("q/upstream.xx", "theirs\n")
	f.write("q/b.xx", rewriteLines(30, 25, 26, "theirs"))
	f.commit("upstream")
	f.git("update-ref", "refs/remotes/origin/main", "HEAD")
	f.git("checkout", "-q", "topic")

	a := func(r ...[2]int) adapterkit.ScopeEntry { return adapterkit.ScopeEntry{Path: "p/a.xx", Ranges: r} }
	b := adapterkit.ScopeEntry{Path: "q/b.xx", Ranges: [][2]int{{7, 9}}}
	untracked := adapterkit.ScopeEntry{Path: "q/new.xx", Ranges: [][2]int{{1, 3}}}
	check := func(when string, want adapterkit.Scope, args ...string) {
		t.Helper()
		f.forget("xx")
		mustFuzz(t, 0, args...)
		if got := f.scope("xx"); !reflect.DeepEqual(got, want) {
			t.Errorf("%s, fuzz %q: scope %v, want %v", when, args, got, want)
		}
	}
	check("clean tree", adapterkit.Scope{a([2]int{3, 4}), b}, "--merge-base-with", "origin/main")
	check("clean tree", adapterkit.Scope{b}, "--changed-from", "HEAD~1")

	edited := strings.Split(rewriteLines(30, 10, 20, "edit"), "\n")
	copy(edited[2:4], []string{"first 3", "first 4"})
	f.write("p/a.xx", strings.Join(edited, "\n"))
	f.write("q/new.xx", "1\n2\n3\n")
	f.write("ignored.xx", "1\n")
	f.write("README.md", "changed\n")
	check("edited tree", adapterkit.Scope{a([2]int{10, 20}), untracked})
	check("edited tree", adapterkit.Scope{a([2]int{10, 20}), b, untracked}, "--changed-from=HEAD~1")
	check("edited tree", adapterkit.Scope{a([2]int{3, 4}, [2]int{10, 20}), b, untracked}, "--merge-base-with=origin/main")
}

func TestFuzzNothingChanged(t *testing.T) {
	f := newFuzzFixture(t, "xx").enter()
	check := func(when string, args ...string) {
		t.Helper()
		lines, _ := mustFuzz(t, 0, args...)
		if len(lines) != 1 || !strings.Contains(lines[0], "nothing to fuzz") {
			t.Errorf("%s, fuzz %q printed %q, want one line saying there is nothing to fuzz", when, args, lines)
		}
		if n := f.campaigns(t, "xx"); n != 0 {
			t.Errorf("%s, fuzz %q started %d campaigns", when, args, n)
		}
	}
	check("clean tree")
	check("clean tree", "--budget", "1s")
	check("clean tree", "--changed-from", "HEAD")
	check("clean tree", "--merge-base-with", "main")
	f.write("README.md", "changed\n")
	f.write("ignored.xx", "changed\n")
	check("no source or test file changed")
	f.write("p/a.xx", numbered(12))
	check("lines only deleted")
}

func TestFuzzPrintsOneLinePerTarget(t *testing.T) {
	f := newFuzzFixture(t, "xx").enter()
	inputs := int64(41)
	counted := ran("PropCounted", "p/a_test.xx", 1)
	counted.Inputs = &inputs
	crashed, namesake := ran("PropTwin", "p/a_test.xx", 5), ran("PropTwin", "q/b_test.xx", 2)
	red := notRan("PropRed", "p/a_test.xx", "failing", "want 1, got 2")
	idle := notRan("PropIdle", "p/a_test.xx", "not-run", "no budget left")
	f.respond("xx", adapterproto.Campaign{
		Targets:  []adapterproto.CampaignTarget{counted, crashed, namesake, red, idle},
		Crashers: []adapterproto.Crasher{crash(crashed)},
	})
	lines, _ := mustFuzz(t, 0, "p")
	for _, c := range []struct {
		target adapterproto.CampaignTarget
		status string
		detail string
	}{
		{counted, "ran", `\b1 run\b.*\b41 inputs\b`},
		{crashed, "crashed", `\b5 runs\b`},
		{namesake, "ran", `\b2 runs\b`},
		{red, "failing", `^want 1, got 2$`},
		{idle, "not-run", `^no budget left$`},
	} {
		got := targetLine(t, lines, "xx", c.target)
		if got[0] != c.status || !regexp.MustCompile(c.detail).MatchString(got[1]) {
			t.Errorf("%s in %s: %q, want status %s and a detail matching %s", c.target.Name, c.target.Path, got, c.status, c.detail)
		}
		if c.target.Inputs == nil && strings.Contains(got[1], "input") {
			t.Errorf("%s: %q gives an input count the adapter did not report", c.target.Name, got[1])
		}
	}
	f.checkLastLine(lines, "2 findings")
	if n := len(f.findings()); n != 2 {
		t.Errorf("the findings file holds %d findings, want the crasher and the failing target", n)
	}
}

var adapterText = rapid.Map(
	rapid.SliceOfN(rapid.OneOf(rapid.SampledFrom([]string{"\t", "\n", "\r\n", "\v", "\f", "\u0085", "\u2028", "  ", "%d", "fuzz: 9 findings in"}), rapid.StringMatching(`[a-zA-Z(\[/.]{1,4}`)), 1, 9),
	func(parts []string) string { return "x" + strings.Join(parts, "") })

func TestFuzzAdapterTextNeverBreaksALine(t *testing.T) {
	f := newFuzzFixture(t, "xx").enter()
	var c adapterproto.Campaign
	for i := range 300 {
		name := fmt.Sprintf("T%d.%s", i, adapterText.Example(i))
		path := fmt.Sprintf("p/t%d_test.xx", i%7)
		switch i % 4 {
		case 0:
			c.Targets = append(c.Targets, notRan(name, path, "not-run", adapterText.Example(1000+i)))
		case 1:
			c.Targets = append(c.Targets, notRan(name, path, "failing", adapterText.Example(1000+i)))
		case 2:
			c.Targets = append(c.Targets, ran(name, path, i))
		case 3:
			tg := ran(name, path, i)
			c.Targets, c.Crashers = append(c.Targets, tg), append(c.Crashers, crash(tg))
		}
	}
	f.respond("xx", c)
	lines, _ := mustFuzz(t, 0, "p")
	want := map[int]string{0: "not-run", 1: "failing", 2: "ran", 3: "crashed"}
	for i, tg := range c.Targets {
		got := targetLine(t, lines, "xx", tg)
		if got[0] != want[i%4] || tg.Reason != "" && got[1] != flat(tg.Reason) {
			t.Errorf("target %q with reason %q printed %q, want status %s and the reason on one line", tg.Name, tg.Reason, got, want[i%4])
		}
	}
	rest := 0
	for _, l := range lines {
		if !strings.HasPrefix(l, "xx\t") {
			rest++
			if !strings.HasPrefix(l, "fuzz: ") {
				t.Errorf("line %q is neither a target nor a summary line", l)
			}
		}
	}
	if rest+len(c.Targets) != len(lines) {
		t.Errorf("%d targets gave %d lines", len(c.Targets), len(lines)-rest)
	}
	f.checkLastLine(lines, "150 findings")
}

func TestFuzzTargetPathWithATabOrNewlineStaysOnOneLine(t *testing.T) {
	f := newFuzzFixture(t, "xx").enter()
	for _, path := range []string{"p/tab\there_test.xx", "p/new\nline_test.xx"} {
		f.respond("xx", adapterproto.Campaign{Targets: []adapterproto.CampaignTarget{ran("PropOdd", path, 1)}})
		lines, _ := mustFuzz(t, 0, "p")
		var got []string
		for _, l := range lines {
			if !strings.HasPrefix(l, "fuzz: ") {
				got = append(got, l)
			}
		}
		if len(got) != 1 || strings.Count(got[0], "\t") != 4 {
			t.Errorf("target file %q printed %q, want one line with five tab-separated fields", path, got)
		}
	}
}

func TestFuzzLastLineCountsTheFindings(t *testing.T) {
	f := newFuzzFixture(t, "xx", "yy").enter()
	cases := map[string]struct {
		xx, yy adapterproto.Campaign
	}{
		"0 findings": {passing("xx"), passing("yy")},
		"1 finding":  {crashing("xx", "A"), passing("yy")},
		"3 findings": {crashing("xx", "A", "B"), crashing("yy", "A")},
	}
	for want, c := range cases {
		f.respond("xx", c.xx)
		f.respond("yy", c.yy)
		lines, _ := mustFuzz(t, 0, "p")
		f.checkLastLine(lines, want)
		if got := len(f.findings()); !strings.HasPrefix(want, fmt.Sprint(got, " ")) {
			t.Errorf("the findings file holds %d findings, want %s", got, want)
		}
		for _, fd := range f.findings() {
			if fd.Kind != "crasher" {
				t.Errorf("finding %+v, want a crasher", fd)
			}
		}
	}
}

func TestFuzzCountsSavedCrashers(t *testing.T) {
	f := newFuzzFixture(t, "xx", "yy").enter()
	save := func(lang, id string) {
		writeAt(t, f.file(lang, "campaign.sh"), "mkdir -p \"$crashers/"+id+"\"; echo bad > \"$crashers/"+id+"/input\"; echo cmd > \"$crashers/"+id+"/command\"\n")
	}
	check := func(when, want string, c adapterproto.Campaign) {
		t.Helper()
		f.respond("xx", c)
		lines, _ := mustFuzz(t, 0, "p")
		if !regexp.MustCompile(`\b` + want + `\b`).MatchString(strings.Join(lines[:len(lines)-1], "\n")) {
			t.Errorf("%s: no line before the last says %q:\n%s", when, want, strings.Join(lines, "\n"))
		}
	}
	save("xx", "aaaa")
	check("first crasher", "1 saved crasher", crashing("xx", "A"))
	writeAt(t, f.file("xx", "campaign.sh"), "")
	check("a campaign that finds nothing", "1 saved crasher", passing("xx"))
	save("xx", "bbbb")
	check("second crasher", "2 saved crashers", crashing("xx", "B"))
	save("yy", "aaaa")
	check("a crasher in another language", "3 saved crashers", passing("xx"))
}

func TestFuzzNoTargetCoversTheScope(t *testing.T) {
	f := newFuzzFixture(t, "xx", "yy").enter()
	f.respond("xx", adapterproto.Campaign{})
	lines, _ := mustFuzz(t, 0, "p")
	out := strings.Join(lines, "\n")
	if n := len(regexp.MustCompile(`(?m)^fuzz: no .*target covers the scope`).FindAllString(out, -1)); n != 1 || !regexp.MustCompile(`no xx .*target covers the scope`).MatchString(out) {
		t.Errorf("want one line saying that no xx target covers the scope:\n%s", out)
	}
	targetLine(t, lines, "yy", passing("yy").Targets[0])
	f.checkLastLine(lines, "0 findings")
}

func TestFuzzLanguageThatCannotBeFuzzed(t *testing.T) {
	breaks := map[string]struct {
		do   func(f fuzzFixture, lang string)
		want string
	}{
		"no campaign support": {func(f fuzzFixture, lang string) { f.adapter(lang, "") }, "does not support campaigns"},
		"tools missing": {func(f fuzzFixture, lang string) {
			f.respond(lang, adapterproto.Campaign{Environment: &adapterproto.Environment{Message: nastyText}})
		}, flat(nastyText)},
		"adapter fails": {func(f fuzzFixture, lang string) {
			writeAt(f.t, f.file(lang, "campaign.sh"), "printf 'broke\\there\\nand there\\n' >&2; exit 3\n")
		}, "broke here and there"},
		"adapter breaks the protocol": {func(f fuzzFixture, lang string) {
			writeAt(f.t, f.file(lang, "campaign.json"), "{}")
		}, "assure-adapter-"},
	}
	for name, b := range breaks {
		for _, pair := range [][2]string{{"xx", "yy"}, {"yy", "xx"}} {
			broken, other := pair[0], pair[1]
			t.Run(name+"/"+broken, func(t *testing.T) {
				f := newFuzzFixture(t, "xx", "yy").enter()
				f.respond(other, crashing(other, "A"))
				b.do(f, broken)
				lines, _ := mustFuzz(t, 1, "p")
				if got := targetLine(t, lines, other, crashing(other, "A").Targets[0]); got[0] != "crashed" {
					t.Errorf("%s printed %q; the other language must still be fuzzed", other, got)
				}
				var named []string
				for _, l := range lines {
					if strings.HasPrefix(l, "fuzz: "+broken+" ") {
						named = append(named, l)
					}
				}
				if len(named) != 1 || !strings.Contains(named[0], b.want) {
					t.Errorf("lines %q name %s; want one, with the reason %q:\n%s", named, broken, b.want, strings.Join(lines, "\n"))
				}
				f.checkLastLine(lines, "1 finding")
			})
		}
	}
}

func TestFuzzBudgetDefaultsToFiveMinutes(t *testing.T) {
	f := newFuzzFixture(t, "xx").enter()
	mustFuzz(t, 0, "p/a.xx")
	if b := f.budget("xx"); b > 5*time.Minute || b < 4*time.Minute+30*time.Second {
		t.Errorf("the adapter got a budget of %s, want just under 5m", b)
	}
}

func TestFuzzBudgetCountsFromCommandStart(t *testing.T) {
	f := newFuzzFixture(t, "xx").enter()
	f.write("p/a.xx", "changed\n")
	writeAt(t, f.file("xx", "classify.sh"), "sleep 1\n")
	for _, args := range [][]string{{"p/a.xx"}, nil} {
		f.forget("xx")
		mustFuzz(t, 0, append(args, "--budget", "40s")...)
		if b := f.budget("xx"); b > 39*time.Second || b <= 0 {
			t.Errorf("fuzz %q: the adapter got %s of 40s after 1s spent finding the scope, want at most 39s", args, b)
		}
	}
}

func TestEvaluateIsTheSameAfterACampaignThatFoundACrasher(t *testing.T) {
	f := newFuzzFixture(t, "xx").enter()
	f.write(".assure/waivers.yaml", envWaivers)
	f.write("p/a.xx", rewriteLines(30, 4, 6, "edit"))
	evaluate := func() (report []byte, output string) {
		t.Helper()
		code, stdout, stderr := assure("evaluate", "--changed-from", "HEAD", "--date", "2026-10-01")
		rep, report := readReport(t, f.repo)
		if e, ok := entry(rep, "VER-TESTS-PASS", "xx"); !ok || e.Status != "pass" {
			t.Fatalf("fixture: VER-TESTS-PASS is %+v, want an evaluated pass\n%s", e, stderr)
		}
		checkCode, checkOut, _ := assure("check", "--fast")
		return report, fmt.Sprint(code, stdout, stderr, checkCode, checkOut)
	}
	wantReport, wantOutput := evaluate()

	f.respond("xx", crashing("xx", "PropBroken"))
	writeAt(t, f.file("xx", "campaign.sh"), "mkdir -p \"$crashers/aaaa\"; echo bad > \"$crashers/aaaa/input\"\n")
	status := gitIn(t, f.root, "status", "--porcelain")
	mustFuzz(t, 0)
	if fs := f.findings(); len(fs) != 1 || fs[0].Kind != "crasher" {
		t.Fatalf("fixture: the campaign found %+v, want one crasher", fs)
	}
	if after := gitIn(t, f.root, "status", "--porcelain"); after != status {
		t.Errorf("the campaign changed git status from\n%s\nto\n%s", status, after)
	}

	gotReport, gotOutput := evaluate()
	if !bytes.Equal(gotReport, wantReport) {
		t.Errorf("the report changed after the campaign\nbefore:\n%s\nafter:\n%s", wantReport, gotReport)
	}
	if gotOutput != wantOutput {
		t.Errorf("evaluate or check --fast printed something else after the campaign\nbefore:\n%s\nafter:\n%s", wantOutput, gotOutput)
	}
}

func TestEvaluateIsTheSameAfterACampaignWhenTheStateDirectoryIsNotIgnored(t *testing.T) {
	f := newFuzzFixture(t, "xx").enter()
	f.write(".gitignore", "")
	f.write("p/a.xx", "changed\n")
	evaluate := func() []byte {
		t.Helper()
		assure("evaluate", "--changed-from", "HEAD", "--date", "2026-10-01")
		_, report := readReport(t, f.repo)
		return report
	}
	evaluate()
	want := evaluate()
	if again := evaluate(); !bytes.Equal(again, want) {
		t.Fatalf("fixture: the report changes without a campaign\n%s\n%s", want, again)
	}
	f.respond("xx", crashing("xx", "PropBroken"))
	writeAt(t, f.file("xx", "campaign.sh"), "mkdir -p \"$crashers/aaaa\"; echo bad > \"$crashers/aaaa/input\"\n")
	mustFuzz(t, 0, "p/a.xx")
	if got := evaluate(); !bytes.Equal(got, want) {
		t.Errorf("the report changed after the campaign\nbefore:\n%s\nafter:\n%s", want, got)
	}
}

func TestFuzzPrintsItsSummaryDespiteAStrayFileAmongSavedCrashers(t *testing.T) {
	f := newFuzzFixture(t, "xx").enter()
	crashers := app.FuzzCrashersDir(filepath.Join(f.root, ".assure", "state"))
	writeAt(t, filepath.Join(crashers, ".DS_Store"), "x")
	writeAt(t, filepath.Join(crashers, "xx", ".DS_Store"), "x")
	writeAt(t, filepath.Join(crashers, "xx", "aaaa", "input"), "bad")
	lines, _ := mustFuzz(t, 0, "p")
	targetLine(t, lines, "xx", passing("xx").Targets[0])
	if out := strings.Join(lines, "\n"); !strings.Contains(out, "1 saved crasher,") {
		t.Errorf("one crasher is saved beside two stray files, but the summary says:\n%s", out)
	}
}

func TestFuzzMergeBaseRefLikeAnOptionIsAUsageError(t *testing.T) {
	f := newFuzzFixture(t, "xx").enter()
	f.write("p/a.xx", "changed\n")
	mustFuzz(t, 2, "--merge-base-with=--octopus")
	if n := f.campaigns(t, "xx"); n != 0 {
		t.Errorf("%d campaigns started", n)
	}
}

func TestFuzzReportsDiscoveryTime(t *testing.T) {
	f := newFuzzFixture(t, "xx").enter()
	writeAt(t, f.file("xx", "campaign.sh"), "sleep 0.3\n")
	spent := regexp.MustCompile(`(?m)^fuzz: xx spent ([0-9.]+)s finding targets and ([0-9.]+)s running them$`)
	for _, c := range []struct {
		seconds                float64
		running                string
		minFinding, maxFinding float64
	}{
		{0, "0.0", 0.3, 30},
		{100, "200.0", 0, 0},
	} {
		a, b := ran("PropA", "p/a_test.xx", 1), ran("PropB", "p/a_test.xx", 1)
		a.Seconds, b.Seconds = c.seconds, c.seconds
		f.respond("xx", adapterproto.Campaign{Targets: []adapterproto.CampaignTarget{a, b}})
		lines, _ := mustFuzz(t, 0, "p")
		got := spent.FindStringSubmatch(strings.Join(lines, "\n"))
		if got == nil {
			t.Fatalf("no line gives the discovery time:\n%s", strings.Join(lines, "\n"))
		}
		finding, err := strconv.ParseFloat(got[1], 64)
		if err != nil || finding < c.minFinding || finding > c.maxFinding || got[2] != c.running {
			t.Errorf("two targets of %gs each in a 0.3s campaign: %q; want %ss running and %g to %gs finding", c.seconds, got[0], c.running, c.minFinding, c.maxFinding)
		}
	}
}
