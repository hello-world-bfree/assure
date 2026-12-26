package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hello-world-bfree/assure/internal/app"
)

// userClone is a clone of github.com/org/repo with no manifest in its work tree, the fake xx
// adapter on PATH, and HOME pointing at an empty directory. It returns the clone and the
// user-level manifest directory for its origin, which the caller fills.
func userClone(t *testing.T) (xxFixture, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	r := newRepo(t, "")
	userAdapter(t)
	r.write("p/x.xx", "one\n")
	r.write("p/x_test.xx", "check one\n")
	r.git("init", "-q", "-b", "main")
	r.git("remote", "add", "origin", "git@github.com:org/repo.git")
	r.git("add", "-A")
	r.git("commit", "-qm", "base")
	r.git("checkout", "-qb", "pr")
	dir := filepath.Join(home, ".config", "assure", "repos", "github.com", "org", "repo")
	return xxFixture{r}, dir
}

// userAdapter is the xx adapter plus classify, which audit needs to place files.
func userAdapter(t *testing.T) {
	t.Helper()
	bin := t.TempDir()
	script := `#!/bin/sh
case "$1" in
describe) printf '%s' '{"protocol":3,"languages":["xx"],"claims":["**/*.xx"],"patterns":{"test":["**/*_test.xx"]},"objectives":{}}' ;;
classify)
  shift
  printf '{"protocol":0,"files":['
  sep=
  for p in "$@"; do
    case "$p" in
    *_test.xx) printf '%s{"path":"%s","language":"xx","role":"test"}' "$sep" "$p"; sep=, ;;
    *.xx) printf '%s{"path":"%s","language":"xx","role":"source"}' "$sep" "$p"; sep=, ;;
    esac
  done
  printf ']}' ;;
*) echo "assure-adapter-xx: unexpected $*" >&2; exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "assure-adapter-xx"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin:/bin")
}

func writeAt(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func gitDir(t *testing.T, dir string) string {
	t.Helper()
	return gitIn(t, dir, "rev-parse", "--absolute-git-dir")
}

// untouched returns a check that the work tree shows exactly what it shows now.
func untouched(t *testing.T, root string) func(after string) {
	t.Helper()
	before := gitIn(t, root, "status", "--porcelain", "--ignored")
	return func(after string) {
		t.Helper()
		if st := gitIn(t, root, "status", "--porcelain", "--ignored"); st != before {
			t.Fatalf("after %s the work tree shows:\n%s\nbefore it showed:\n%s\na run under a user-level manifest must create no file in the work tree", after, st, before)
		}
	}
}

func TestUserLevelWaiversApplyAndStateStaysInGitDir(t *testing.T) {
	f, dir := userClone(t)
	writeAt(t, filepath.Join(dir, "assurance.yaml"), xxManifest)
	writeAt(t, filepath.Join(dir, "waivers.yaml"), xxWaivers)
	handEdit(f)
	f.commit()
	same := untouched(t, f.root)
	code, stdout, stderr := assure("evaluate", "--changed-from", "main", "--date", "2026-10-01")
	if code != 0 {
		t.Fatalf("got %d\n%s\n%s; every objective is waived by the user-level waivers.yaml beside the manifest", code, stdout, stderr)
	}
	if _, err := os.Stat(filepath.Join(gitDir(t, f.root), "assure", "state", app.ReportFile)); err != nil {
		t.Fatalf("no report under the git dir: %v", err)
	}
	same("evaluate")
}

func TestWorkTreeWaiversIgnoredUnderUserLevelManifest(t *testing.T) {
	f, dir := userClone(t)
	writeAt(t, filepath.Join(dir, "assurance.yaml"), xxManifest)
	f.write(".assure/waivers.yaml", xxWaivers)
	handEdit(f)
	f.commit()
	code, stdout, stderr := assure("evaluate", "--changed-from", "main", "--date", "2026-10-01")
	if code != 1 {
		t.Fatalf("got %d\n%s\n%s; want 1: the work tree's .assure/waivers.yaml belongs to no manifest in use, so nothing is waived", code, stdout, stderr)
	}
}

func TestCheckLeavesUserLevelCloneClean(t *testing.T) {
	f, dir := userClone(t)
	writeAt(t, filepath.Join(dir, "assurance.yaml"), xxManifest)
	handEdit(f)
	same := untouched(t, f.root)
	if code, stdout, stderr := assure("check", "--fast"); code != 0 {
		t.Fatalf("got %d\n%s\n%s", code, stdout, stderr)
	}
	same("check")
	if _, err := os.Stat(filepath.Join(gitDir(t, f.root), "assure", "state")); err != nil {
		t.Fatalf("check wrote no state under the git dir: %v", err)
	}
}

func TestUserLevelStateIsPerWorktree(t *testing.T) {
	f, dir := userClone(t)
	writeAt(t, filepath.Join(dir, "assurance.yaml"), xxManifest)
	wt := f.root + "-wt"
	f.git("worktree", "add", "-q", wt, "main")
	t.Cleanup(func() { _ = os.RemoveAll(wt) })
	for _, root := range []string{f.root, wt} {
		t.Chdir(root)
		if err := os.WriteFile(filepath.Join(root, "p", "x.xx"), []byte("edit in "+root+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		same := untouched(t, root)
		if code, stdout, stderr := assure("check", "--fast"); code != 0 {
			t.Fatalf("%s: got %d\n%s\n%s", root, code, stdout, stderr)
		}
		same("check in " + root)
	}
	mainState := filepath.Join(gitDir(t, f.root), "assure", "state")
	wtState := filepath.Join(gitDir(t, wt), "assure", "state")
	if mainState == wtState {
		t.Fatalf("both worktrees resolve state to %s", mainState)
	}
	for _, s := range []string{mainState, wtState} {
		if _, err := os.Stat(filepath.Join(s, "adapters.json")); err != nil {
			t.Errorf("no adapter cache in %s: %v; each worktree keeps its own state", s, err)
		}
	}
}

func TestAuditUnderUserLevelManifestIsCleanAndNamesItsFindings(t *testing.T) {
	f, dir := userClone(t)
	writeAt(t, filepath.Join(dir, "assurance.yaml"), xxManifest)
	same := untouched(t, f.root)
	code, stdout, stderr := assure("audit", ".")
	if code != 0 {
		t.Fatalf("got %d\n%s\n%s", code, stdout, stderr)
	}
	findings := app.AuditFindingsPath(filepath.Join(gitDir(t, f.root), "assure", "state"))
	if !strings.Contains(stdout+stderr, findings) {
		t.Errorf("output does not name %s; the audit skill reads the findings path from its 'audit: ... in <path>' line:\n%s\n%s", findings, stdout, stderr)
	}
	data, err := os.ReadFile(findings)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Dirty bool `json:"dirty"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	if out.Dirty {
		t.Error("audit marked a clean clone dirty; state under the git dir is not a change to the code")
	}
	same("audit")
}

func TestEveryCommandWarnsWhenBothManifestsApply(t *testing.T) {
	f, dir := userClone(t)
	user := filepath.Join(dir, "assurance.yaml")
	writeAt(t, user, xxManifest)
	f.write("assurance.yaml", xxManifest)
	f.write(".assure/waivers.yaml", xxWaivers)
	handEdit(f)
	for _, args := range [][]string{
		{"context"},
		{"check", "--fast"},
		{"evaluate", "--changed-from", "main", "--date", "2026-10-01"},
		{"audit", "."},
	} {
		code, stdout, stderr := assure(args...)
		if code == 2 {
			t.Fatalf("%v: exit 2\n%s\n%s", args, stdout, stderr)
		}
		if !strings.Contains(stderr, "warning:") || !strings.Contains(stderr, user) {
			t.Errorf("%v: stderr %q; want a warning naming the ignored user-level manifest %s", args, stderr, user)
		}
	}
	if _, err := os.Stat(filepath.Join(f.root, ".assure", "state", app.ReportFile)); err != nil {
		t.Errorf("the in-repo manifest governs, so evaluate writes its report under .assure/state: %v", err)
	}
}

func TestInitUserWritesTheTemplateOnce(t *testing.T) {
	f, dir := userClone(t)
	want := filepath.Join(dir, "assurance.yaml")
	plainCode, plain, _ := assure("init")
	code, stdout, stderr := assure("init", "--user")
	if code != 0 || strings.TrimSpace(stdout) != want {
		t.Fatalf("got %d %q %q; want the path %s printed", code, stdout, stderr, want)
	}
	data, err := os.ReadFile(want)
	if err != nil || plainCode != 0 || string(data) != plain {
		t.Fatalf("user-level file (%v) differs from the plain init template (exit %d)", err, plainCode)
	}
	if code, _, _ := assure("context"); code != 0 {
		t.Fatalf("context exit %d; the written template is the manifest discovery finds", code)
	}
	if err := os.WriteFile(want, []byte("edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, stderr = assure("init", "--user")
	if after, _ := os.ReadFile(want); code == 0 || string(after) != "edited\n" || !strings.Contains(stderr, want) {
		t.Fatalf("second init --user: exit %d, file %q, stderr %q; it must refuse, name the file, and leave it unchanged", code, after, stderr)
	}
	if st := gitIn(t, f.root, "status", "--porcelain", "--ignored"); st != "" {
		t.Fatalf("init --user touched the work tree:\n%s", st)
	}
}

func TestInitUserWithoutOriginWritesNothing(t *testing.T) {
	f, _ := userClone(t)
	f.git("remote", "remove", "origin")
	code, _, stderr := assure("init", "--user")
	if code == 0 || !strings.Contains(stderr, "origin") {
		t.Fatalf("got %d %q; want a non-zero exit naming the missing origin", code, stderr)
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("HOME"), ".config")); err == nil {
		t.Fatal("init --user without an origin created files under HOME")
	}
}
