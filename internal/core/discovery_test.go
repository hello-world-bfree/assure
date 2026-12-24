package core

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// userHome points HOME at a fresh directory and isolates git from the user's config, so
// discovery sees only the user-level manifests a test writes.
func userHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	return home
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// clone makes a git repository with one commit and the given origin ("" for none).
func clone(t *testing.T, origin string) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "init", "-q")
	runGit(t, dir, "commit", "-q", "--allow-empty", "-m", "base")
	if origin != "" {
		runGit(t, dir, "remote", "add", "origin", origin)
	}
	return dir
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

func userManifest(t *testing.T, home, key, extra string) string {
	t.Helper()
	p := filepath.Join(home, ".config", "assure", "repos", filepath.FromSlash(key), ManifestName)
	writeAt(t, p, manifestYAML()+extra)
	return p
}

func find(t *testing.T, dir string) Location {
	t.Helper()
	loc, err := FindManifest(dir)
	if err != nil {
		t.Fatalf("FindManifest(%s): %v", dir, err)
	}
	return loc
}

func TestInRepoManifestInSubdirectoryKeepsItsRoot(t *testing.T) {
	userHome(t)
	repo := clone(t, "")
	writeAt(t, filepath.Join(repo, "svc", ManifestName), manifestYAML())
	sub := filepath.Join(repo, "svc", "api")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	loc := find(t, sub)
	want := filepath.Join(repo, "svc")
	if loc.Kind != InRepo || loc.RepoRoot != want || loc.ConfigDir != filepath.Join(want, ".assure") || loc.StateDir != filepath.Join(want, ".assure", "state") {
		t.Fatalf("got %+v; an in-repo manifest in svc/ roots tests, config and state at svc/ as before user-level manifests existed", loc)
	}
}

func TestUserLevelManifestForOrigin(t *testing.T) {
	home := userHome(t)
	repo := clone(t, "git@github.com:org/repo.git")
	file := userManifest(t, home, "github.com/org/repo", "")
	sub := filepath.Join(repo, "internal", "x")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	loc := find(t, sub)
	gitDir := filepath.Join(repo, ".git")
	if loc.Kind != UserLevel || loc.File != file || loc.RepoRoot != repo || loc.ConfigDir != filepath.Dir(file) || loc.StateDir != filepath.Join(gitDir, "assure", "state") {
		t.Fatalf("got %+v; want file %s rooted at %s, config beside the manifest, state under %s", loc, file, repo, gitDir)
	}
	m, err := LoadManifest(loc)
	if err != nil {
		t.Fatal(err)
	}
	if m.RepoRoot != repo || len(m.Warnings) != 0 {
		t.Fatalf("root %s warnings %v", m.RepoRoot, m.Warnings)
	}
}

func TestUserLevelManifestInLinkedWorktree(t *testing.T) {
	home := userHome(t)
	repo := clone(t, "https://github.com/org/repo")
	file := userManifest(t, home, "github.com/org/repo", "")
	wt := filepath.Join(filepath.Dir(repo), filepath.Base(repo)+"-wt")
	runGit(t, repo, "worktree", "add", "-q", wt)
	t.Cleanup(func() { _ = os.RemoveAll(wt) })
	loc := find(t, wt)
	ownGitDir := runGit(t, wt, "rev-parse", "--absolute-git-dir")
	if loc.File != file || loc.RepoRoot != wt || loc.StateDir != filepath.Join(ownGitDir, "assure", "state") {
		t.Fatalf("got %+v; a linked worktree uses the clone's user-level manifest, its own top level, and state under its own git dir %s", loc, ownGitDir)
	}
	if main := find(t, repo); main.StateDir == loc.StateDir {
		t.Fatalf("both worktrees share state dir %s", loc.StateDir)
	}
}

func TestNoUserLevelManifestWithoutOriginOrGit(t *testing.T) {
	home := userHome(t)
	userManifest(t, home, "github.com/org/repo", "")
	for name, dir := range map[string]string{
		"no origin":    clone(t, ""),
		"local origin": clone(t, "/srv/git/repo.git"),
		"not git":      t.TempDir(),
	} {
		if loc, err := FindManifest(dir); !errors.Is(err, ErrNoManifest) {
			t.Errorf("%s: got %+v, %v; want ErrNoManifest", name, loc, err)
		}
	}
}

func TestForkFoundThroughMatch(t *testing.T) {
	home := userHome(t)
	repo := clone(t, "git@github.com:me/repo.git")
	file := userManifest(t, home, "github.com/org/repo", "match:\n  - https://github.com/me/repo\n")
	userManifest(t, home, "github.com/org/other", "match:\n  - https://github.com/me/other\n")
	writeAt(t, filepath.Join(home, ".config", "assure", "repos", "broken", ManifestName), ": not yaml [")
	if loc := find(t, repo); loc.File != file {
		t.Fatalf("got %s, want %s through match:", loc.File, file)
	}
}

func TestOwnPathBeatsMatch(t *testing.T) {
	home := userHome(t)
	repo := clone(t, "git@github.com:me/repo.git")
	own := userManifest(t, home, "github.com/me/repo", "")
	userManifest(t, home, "github.com/org/repo", "match:\n  - git@github.com:me/repo.git\n")
	if loc := find(t, repo); loc.File != own {
		t.Fatalf("got %s, want the origin's own %s", loc.File, own)
	}
}

func TestAmbiguousMatchNamesEveryFile(t *testing.T) {
	home := userHome(t)
	repo := clone(t, "git@github.com:me/repo.git")
	a := userManifest(t, home, "github.com/a/repo", "match:\n  - https://github.com/me/repo\n")
	b := userManifest(t, home, "github.com/b/repo", "match:\n  - ssh://git@github.com/me/repo.git\n")
	_, err := FindManifest(repo)
	if err == nil || errors.Is(err, ErrNoManifest) || !strings.Contains(err.Error(), a) || !strings.Contains(err.Error(), b) {
		t.Fatalf("got %v; want an error naming %s and %s", err, a, b)
	}
}

func TestInRepoManifestWinsAndWarns(t *testing.T) {
	home := userHome(t)
	repo := clone(t, "git@github.com:org/repo.git")
	writeAt(t, filepath.Join(repo, ManifestName), manifestYAML())
	user := userManifest(t, home, "github.com/org/repo", "")
	loc := find(t, repo)
	if loc.Kind != InRepo || loc.File != filepath.Join(repo, ManifestName) {
		t.Fatalf("got %+v; the in-repo manifest wins", loc)
	}
	m, err := LoadManifest(loc)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Warnings) != 1 || !strings.Contains(m.Warnings[0].Message, user) {
		t.Fatalf("warnings %v; want one naming the ignored %s", m.Warnings, user)
	}
}

func TestMatchInRepoManifestWarns(t *testing.T) {
	userHome(t)
	repo := clone(t, "")
	writeAt(t, filepath.Join(repo, ManifestName), manifestYAML()+"match:\n  - https://github.com/me/repo\n")
	m, err := LoadManifest(find(t, repo))
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Warnings) != 1 || m.Warnings[0].Location != "/match" || m.Warnings[0].Line == 0 {
		t.Fatalf("warnings %v; want one located at /match", m.Warnings)
	}
}
