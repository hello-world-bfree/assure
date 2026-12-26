package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/hello-world-bfree/assure/internal/core"
)

type changedRepo struct {
	git string
	sub string
	m   *core.Manifest
}

func newChangedRepo(t *testing.T, sub string) changedRepo {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dir, filepath.FromSlash(sub))
	putFile(t, root, core.ManifestName, scopeManifest)
	putFile(t, dir, ".gitignore", "ign*\n**/.assure/state/\n")
	auditGit(t, dir, "init", "-q")
	auditGit(t, dir, "config", "gc.auto", "0")
	commitFixture(t, dir)
	m, err := ManifestFor(root)
	if err != nil {
		t.Fatal(err)
	}
	return changedRepo{git: dir, sub: sub, m: m}
}

func changedEnv(t *testing.T) {
	t.Helper()
	isolateGit(t)
	bin := scopeAdapters(t, "xx", "yy")
	t.Cleanup(func() { _ = os.RemoveAll(bin) })
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin:/bin")
}

func (r changedRepo) abs(rel string) string {
	return filepath.Join(r.git, filepath.FromSlash(r.sub+rel))
}

func (r changedRepo) put(t fataler, rel string, lines []string) {
	t.Helper()
	if lines == nil {
		if err := os.RemoveAll(r.abs(rel)); err != nil {
			t.Fatalf("%v", err)
		}
		return
	}
	putFile(t, r.git, r.sub+rel, strings.Join(lines, ""))
}

// history holds one file's lines at the base commit, at HEAD, and in the work tree. nil is absent.
// Every line is unique, so the changed lines are the ones the older version lacks.
type history struct{ base, head, work []string }

var changedPaths = []string{"m.xx", "a/m.xx", "a/m_test.xx", "a/b c.xx", "a/é.xx", "a/m.gen.xx", "a/m.cfg.xx", "c/n.yy", "c/n_test.yy", "a/m.md", "a/ign.xx"}

func drawVersion(t *rapid.T, prev []string, tag string) []string {
	switch rapid.IntRange(0, 5).Draw(t, tag+" change") {
	case 0:
		return nil
	case 1, 2:
		return prev
	}
	next := []string{}
	add := func(i int) {
		for k := range rapid.SampledFrom([]int{0, 0, 1, 2}).Draw(t, tag+" inserts") {
			next = append(next, fmt.Sprintf("%s %d.%d\n", tag, i, k))
		}
	}
	for i, l := range prev {
		add(i)
		if rapid.IntRange(0, 3).Draw(t, tag+" keep") > 0 {
			next = append(next, l)
		}
	}
	add(len(prev))
	return next
}

func wantRanges(now, before []string) [][2]int {
	var out [][2]int
	for i, l := range now {
		if slices.Contains(before, l) {
			continue
		}
		if n := len(out); n > 0 && out[n-1][1] == i {
			out[n-1][1] = i + 1
		} else {
			out = append(out, [2]int{i + 1, i + 1})
		}
	}
	return out
}

func (h history) want(sinceHead, staged bool) [][2]int {
	if h.head == nil && !staged {
		return wantRanges(h.work, nil)
	}
	if sinceHead {
		return wantRanges(h.work, h.head)
	}
	return wantRanges(h.work, h.base)
}

func drawHistory(t *rapid.T, rel string) history {
	h := history{base: drawVersion(t, nil, rel+" base")}
	h.head = drawVersion(t, h.base, rel+" head")
	h.work = drawVersion(t, h.head, rel+" work")
	if strings.Contains(rel, "ign") {
		h.base, h.head = nil, nil
	}
	return h
}

func (r changedRepo) commit(t fataler) string {
	t.Helper()
	auditGit(t, r.git, "add", "-A")
	auditGit(t, r.git, "commit", "-q", "--allow-empty", "-m", "c")
	return auditGit(t, r.git, "rev-parse", "HEAD")
}

func (r changedRepo) play(t fataler, hs map[string]history, outside history, staged bool) {
	t.Helper()
	write := func(pick func(history) []string) {
		for rel, h := range hs {
			r.put(t, rel, pick(h))
		}
		if r.sub != "" {
			putFile(t, r.git, "outside.xx", strings.Join(pick(outside), ""))
		}
	}
	write(func(h history) []string { return h.base })
	r.commit(t)
	write(func(h history) []string { return h.head })
	r.commit(t)
	write(func(h history) []string { return h.work })
	if staged {
		auditGit(t, r.git, "add", "-A")
	}
}

func TestChangedScopeIsTheLinesAddedOrChangedSinceTheRef(t *testing.T) {
	changedEnv(t)
	repos := map[string]changedRepo{"": newChangedRepo(t, ""), "mod/": newChangedRepo(t, "mod/")}
	rapid.Check(t, func(rt *rapid.T) {
		r := repos[rapid.SampledFrom([]string{"", "mod/"}).Draw(rt, "manifest dir")]
		hs := map[string]history{}
		for _, rel := range changedPaths {
			hs[rel] = drawHistory(rt, rel)
		}
		staged := rapid.Bool().Draw(rt, "staged")
		r.play(rt, hs, drawHistory(rt, "outside.xx"), staged)
		sinceHead := rapid.Bool().Draw(rt, "since HEAD")
		ref := "HEAD~1"
		if sinceHead {
			ref = "HEAD"
		}
		want := []ScopeFile{}
		for _, rel := range changedPaths {
			lang, role := scopeClaim(rel)
			rs := hs[rel].want(sinceHead, staged)
			if (role == "source" || role == "test") && !strings.Contains(rel, "ign") && len(rs) > 0 {
				want = append(want, ScopeFile{Path: rel, Lang: lang, Role: role, Ranges: rs})
			}
		}
		slices.SortFunc(want, func(a, b ScopeFile) int { return strings.Compare(a.Path, b.Path) })
		got, err := ChangedScope(r.m, ref)
		if err != nil {
			rt.Fatalf("ChangedScope(%s): %v", ref, err)
		}
		if len(got) != len(want) || (len(want) > 0 && !reflect.DeepEqual(got, want)) {
			rt.Fatalf("since %s (staged %v):\n got %+v\nwant %+v\nhistories %+q", ref, staged, got, want, hs)
		}
	})
}

func TestChangedScopeOfADeletionOnlyChangeOrACleanTreeIsEmpty(t *testing.T) {
	changedEnv(t)
	r := newChangedRepo(t, "")
	r.put(t, "a.xx", []string{"1\n", "2\n", "3\n"})
	r.put(t, "gone.xx", []string{"1\n"})
	r.commit(t)
	check := func(when string) {
		t.Helper()
		if got, err := ChangedScope(r.m, "HEAD"); err != nil || len(got) != 0 {
			t.Errorf("%s: got %+v, %v; want an empty scope and no error", when, got, err)
		}
	}
	check("nothing changed")
	r.put(t, "a.xx", []string{"1\n", "3\n"})
	r.put(t, "gone.xx", nil)
	check("deletions only")
}

func TestChangedScopeUnresolvableRefIsAUsageErrorNamingIt(t *testing.T) {
	changedEnv(t)
	r := newChangedRepo(t, "")
	for _, ref := range []string{"no-such-branch", "", "--all", "HEAD~99", strings.Repeat("0", 39)} {
		got, err := ChangedScope(r.m, ref)
		if ue, ok := errors.AsType[*UsageError](err); !ok || ue.Arg != ref {
			t.Errorf("ref %q: got %+v, %v; want a *UsageError for it, so the command exits 2", ref, got, err)
		}
	}
}

func TestChangedScopeAcceptsABranchTagOrCommit(t *testing.T) {
	changedEnv(t)
	r := newChangedRepo(t, "")
	auditGit(t, r.git, "tag", "-a", "-m", "v1", "v1")
	auditGit(t, r.git, "branch", "base")
	sha := auditGit(t, r.git, "rev-parse", "HEAD")
	r.put(t, "a.xx", []string{"1\n", "2\n"})
	r.commit(t)
	want := []ScopeFile{{Path: "a.xx", Lang: "xx", Role: "source", Ranges: [][2]int{{1, 2}}}}
	for _, ref := range []string{"v1", "base", sha} {
		if got, err := ChangedScope(r.m, ref); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("since %s: got %+v, %v; want %+v", ref, got, err, want)
		}
	}
}

// git lists an untracked repository or symlink like any other untracked path, though it has no
// lines to read.
func TestChangedScopeIgnoresUntrackedPathsWithoutLines(t *testing.T) {
	changedEnv(t)
	link := func(target string) func(*testing.T, changedRepo) {
		return func(t *testing.T, r changedRepo) {
			if err := os.Symlink(target, r.abs("link")); err != nil {
				t.Fatal(err)
			}
		}
	}
	cases := map[string]func(*testing.T, changedRepo){
		"nested repository": func(t *testing.T, r changedRepo) {
			putFile(t, r.git, "nested/n.xx", "1\n")
			auditGit(t, r.abs("nested"), "init", "-q")
			commitFixture(t, r.abs("nested"))
		},
		"dangling symlink":       link("no-such-file"),
		"symlink to a directory": link("a"),
	}
	want := []ScopeFile{{Path: "a/m.xx", Lang: "xx", Role: "source", Ranges: [][2]int{{1, 1}}}}
	for name, add := range cases {
		t.Run(name, func(t *testing.T) {
			r := newChangedRepo(t, "")
			r.put(t, "a/m.xx", []string{"1\n"})
			add(t, r)
			if got, err := ChangedScope(r.m, "HEAD"); err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("got %+v, %v; want %+v: the untracked path must not stop the campaign", got, err, want)
			}
		})
	}
}

func TestChangedScopeDoesNotDependOnTheUsersGitConfig(t *testing.T) {
	changedEnv(t)
	settings := map[string][]string{
		"inter-hunk context": {"diff.interHunkContext", "5"},
		"context":            {"diff.context", "5"},
		"mnemonic prefix":    {"diff.mnemonicPrefix", "true"},
		"color":              {"color.ui", "always"},
		"renames":            {"diff.renames", "copies"},
		"textconv":           {"diff.up.textconv", "sed p"},
	}
	want := []ScopeFile{{Path: "a.xx", Lang: "xx", Role: "source", Ranges: [][2]int{{2, 2}, {5, 5}}}}
	for name, kv := range settings {
		t.Run(name, func(t *testing.T) {
			r := newChangedRepo(t, "")
			putFile(t, r.git, ".gitattributes", "*.xx diff=up\n")
			r.put(t, "a.xx", []string{"1\n", "2\n", "3\n", "4\n", "5\n", "6\n"})
			r.commit(t)
			r.put(t, "a.xx", []string{"1\n", "two\n", "3\n", "4\n", "five\n", "6\n"})
			auditGit(t, r.git, "config", kv[0], kv[1])
			if got, err := ChangedScope(r.m, "HEAD"); err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("with %s=%s: got %+v, %v; want %+v", kv[0], kv[1], got, err, want)
			}
		})
	}
}
