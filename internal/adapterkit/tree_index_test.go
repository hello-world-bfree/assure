package adapterkit

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWorkTreeDanglingSymlink(t *testing.T) {
	isolateGitConfig(t)
	top := realTempDir(t)
	if err := os.Symlink("missing.txt", filepath.Join(top, "dangling")); err != nil {
		t.Fatal(err)
	}
	git(t, top, "init", "-q")
	git(t, top, "add", "-A")
	dst := filepath.Join(t.TempDir(), "copy")
	if err := WorkTree(top, top, dst); err != nil {
		t.Fatal(err)
	}
	if got, err := os.Readlink(filepath.Join(dst, "dangling")); err != nil || got != "missing.txt" {
		t.Fatalf("tracked dangling symlink in copy: %q, %v", got, err)
	}
}

func copyConflicted(t *testing.T, mode string, prepare func(file string)) error {
	t.Helper()
	isolateGitConfig(t)
	top := realTempDir(t)
	writeFile(t, filepath.Join(top, "target"), "x")
	git(t, top, "init", "-q")
	git(t, top, "add", "-A")
	hash, err := exec.Command("git", "-C", top, "hash-object", "-w", filepath.Join(top, "target")).Output()
	if err != nil {
		t.Fatal(err)
	}
	h := strings.TrimSpace(string(hash))
	prepare(filepath.Join(top, "f"))
	cmd := exec.Command("git", "-C", top, "update-index", "--index-info")
	cmd.Stdin = strings.NewReader(mode + " " + h + " 1\tf\n" + mode + " " + h + " 2\tf\n" + mode + " " + h + " 3\tf\n")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	return WorkTree(top, top, filepath.Join(t.TempDir(), "copy"))
}

func TestWorkTreeConflictedSymlink(t *testing.T) {
	if err := copyConflicted(t, "120000", func(f string) {
		if err := os.Symlink("target", f); err != nil {
			t.Fatal(err)
		}
	}); err != nil {
		t.Fatal(err)
	}
}

func TestWorkTreeConflictedReadOnlyFile(t *testing.T) {
	if err := copyConflicted(t, "100644", func(f string) {
		writeFile(t, f, "x")
		if err := os.Chmod(f, 0o444); err != nil {
			t.Fatal(err)
		}
	}); err != nil {
		t.Fatal(err)
	}
}

func dirBecameLink(t *testing.T, absolute bool) {
	t.Helper()
	isolateGitConfig(t)
	top := realTempDir(t)
	writeFile(t, filepath.Join(top, "d", "f.txt"), "old")
	writeFile(t, filepath.Join(top, "z", "f.txt"), "z")
	git(t, top, "init", "-q")
	git(t, top, "add", "-A")
	if err := os.Rename(filepath.Join(top, "d"), filepath.Join(t.TempDir(), "gone")); err != nil {
		t.Fatal(err)
	}
	link := "z"
	if absolute {
		link = filepath.Join(top, "z")
	}
	if err := os.Symlink(link, filepath.Join(top, "d")); err != nil {
		t.Fatal(err)
	}
	past := time.Unix(1_000_000, 0)
	orig := filepath.Join(top, "z", "f.txt")
	if err := os.Chtimes(orig, past, past); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "copy")
	if err := WorkTree(top, top, dst); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(orig); err != nil || !info.ModTime().Equal(past) {
		t.Errorf("the original z/f.txt was rewritten: %v, %v", info, err)
	}
	if got, err := os.Readlink(filepath.Join(dst, "d")); err != nil || got != link {
		t.Errorf("d in the copy: %q, %v; want a symlink to %s", got, err, link)
	}
}

func TestWorkTreeDirBecameRelativeLink(t *testing.T) { dirBecameLink(t, false) }
func TestWorkTreeDirBecameAbsoluteLink(t *testing.T) { dirBecameLink(t, true) }
