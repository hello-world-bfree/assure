package adapterkit

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func unitsRepo(t *testing.T, files ...string) string {
	t.Helper()
	top, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", top, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	for _, f := range files {
		p := filepath.Join(top, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		content := ""
		if filepath.Base(f) == ".gitignore" {
			content = "ignored/\n"
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return top
}

func TestUnitsBelow(t *testing.T) {
	for name, tc := range map[string]struct {
		root  string
		files []string
		want  []string
	}{
		"none":                          {".", []string{"x.txt"}, nil},
		"each project, sorted":          {".", []string{"b/m", "b/lock", "a/m", "a/lock"}, []string{"a", "b"}},
		"any of the lockfile names":     {".", []string{"a/m", "a/lock", "b/m", "b/lock2", "c/m"}, []string{"a", "b"}},
		"unlocked beside locked":        {".", []string{"app/m", "app/lock", "fixtures/m"}, []string{"app"}},
		"no lockfile anywhere":          {".", []string{"a/m", "b/m"}, []string{"a", "b"}},
		"lockfile above the projects":   {".", []string{"lock", "a/m", "b/m"}, []string{"a", "b"}},
		"inside another":                {".", []string{"a/m", "a/lock", "a/sub/deep/m", "a/sub/deep/lock"}, []string{"a"}},
		"locked inside unlocked":        {".", []string{"a/m", "a/sub/m", "a/sub/lock"}, []string{"a/sub"}},
		"a name that only extends":      {".", []string{"a/m", "a/lock", "a-b/m", "a-b/lock"}, []string{"a", "a-b"}},
		"ignored and node_modules":      {".", []string{".gitignore", "ignored/m", "ignored/lock", "a/node_modules/d/m", "a/node_modules/d/lock"}, nil},
		"another file with that suffix": {".", []string{"a/xm", "a/lock"}, nil},
		"outside the root":              {"svc", []string{"svc/a/m", "svc/a/lock", "other/m", "other/lock"}, []string{"svc/a"}},
	} {
		t.Run(name, func(t *testing.T) {
			top := unitsRepo(t, tc.files...)
			got, err := UnitsBelow(top, filepath.Join(top, tc.root), "m", "lock", "lock2")
			if err != nil {
				t.Fatal(err)
			}
			for i := range got {
				got[i] = RelSlash(top, got[i])
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestUnitsBelowReportsAGitFailure(t *testing.T) {
	dir := t.TempDir()
	if got, err := UnitsBelow(dir, filepath.Join(dir, "missing"), "m"); err == nil {
		t.Fatalf("got %q; a listing that failed must not read as a repository with no projects", got)
	}
}

func TestWithin(t *testing.T) {
	for p, want := range map[string]bool{"/r": true, "/r/a": true, "/r/..a": true, "/": false, "/rx": false, "/q/a": false} {
		if Within("/r", p) != want {
			t.Errorf("Within(/r, %s) = %v, want %v", p, !want, want)
		}
	}
}

// The script runs from the root with CDPATH set, which would otherwise send cd to a decoy directory.
func TestInstallInRunsInTheDirectoryAndComesBack(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	name := rapid.OneOf(rapid.SampledFrom([]string{"agent", "-n", "a b", "it's", "$HOME", "~", "a;b"}), rapid.StringMatching(`[a-z '"$&-]{1,8}`))
	rapid.Check(t, func(t *rapid.T) {
		n := name.Draw(t, "name")
		root, err := os.MkdirTemp(base, "r")
		if err != nil {
			t.Fatal(err)
		}
		dir := root
		if rapid.Bool().Draw(t, "below") {
			dir = filepath.Join(root, n)
		}
		decoy := filepath.Join(root, "decoy")
		for _, d := range []string{dir, filepath.Join(decoy, n)} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		script := "set -eu\n" + InstallIn(root, dir, "pwd -P") + "\npwd -P\n"
		cmd := exec.Command("sh", "-c", script)
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "CDPATH="+decoy)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", script, err, out)
		}
		if got, want := string(out), dir+"\n"+root+"\n"; got != want {
			t.Fatalf("%s\nprinted %q, want %q", script, got, want)
		}
	})
}

func TestInstallInLeavesTheRootsLineAlone(t *testing.T) {
	if got := InstallIn("/r", "/r", "npm ci"); got != "npm ci" {
		t.Fatalf("got %q", got)
	}
	if got := InstallIn("/r", "/r/web", "npm ci"); !strings.Contains(got, "web") || got == "npm ci" {
		t.Fatalf("got %q", got)
	}
}
