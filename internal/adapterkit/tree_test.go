package adapterkit

import (
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

const (
	treeAbsent           = "absent"
	treeCommitted        = "committed"
	treeEdited           = "edited, uncommitted"
	treeStaged           = "edited, staged"
	treeDeleted          = "committed, then deleted"
	treeUntracked        = "untracked"
	treeLink             = "committed symlink"
	treeUntrackedLink    = "untracked symlink"
	treeFileBecameLink   = "committed file replaced by a symlink"
	treeWorkIgnore       = "*.log\nignored/\n"
	treeLinkTarget       = "anchor.txt"
	treeLinkTargetFolder = "folder"
)

var treeStates = []string{treeAbsent, treeCommitted, treeEdited, treeStaged, treeDeleted, treeUntracked, treeLink, treeUntrackedLink, treeFileBecameLink}

func treeIgnored(p string) bool {
	return strings.HasSuffix(p, ".log") || slices.Contains(strings.Split(path.Dir(p), "/"), "ignored")
}

// treePool holds, for a unit at rel, files in the unit, in each directory above it, and in
// siblings of both, each with an ignored counterpart. Paths repeat across units on purpose:
// "a/x.go" is in the unit for "a", an ancestor's own file for "a/b", and plain content for ".".
func treePool(rel string) []string {
	pool := []string{"go.mod", "top.log", "sib/s.go", "sib/ignored/z.go", "a/x.go", "a/sib/t.go", "a/top.log"}
	for _, p := range []string{"m.go", "deep/er/f.txt", "ignored/z.go", "y.log", "sp ace\n\"é\".txt"} {
		pool = append(pool, path.Join(rel, p))
	}
	slices.Sort(pool)
	return slices.Compact(pool)
}

// inWorkTree is the documented extent: the unit's files, and files directly in a directory above it.
func inWorkTree(rel, p string) bool {
	if rel == "." || strings.HasPrefix(p, rel+"/") {
		return true
	}
	dir := path.Dir(p)
	return dir == "." || strings.HasPrefix(rel, dir+"/")
}

func linkAt(t fataler, top, p, target string) string {
	t.Helper()
	file := filepath.Join(top, filepath.FromSlash(p))
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatalf("%v", err)
	}
	rel, err := filepath.Rel(filepath.Dir(file), filepath.Join(top, target))
	if err != nil {
		t.Fatalf("%v", err)
	}
	if err := os.Symlink(rel, file); err != nil {
		t.Fatalf("%v", err)
	}
	return "-> " + rel
}

func removeFile(t fataler, file string) {
	t.Helper()
	if err := os.Remove(file); err != nil {
		t.Fatalf("%v", err)
	}
}

// readTree maps each file under dir to its bytes, or to "-> target" for a symlink. It skips .git.
func readTree(t fataler, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.Name() == ".git":
			return filepath.SkipDir
		case d.IsDir():
			return nil
		case d.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(p)
			out[RelSlash(dir, p)] = "-> " + target
			return err
		}
		data, err := os.ReadFile(p)
		out[RelSlash(dir, p)] = string(data)
		return err
	})
	if err != nil {
		t.Fatalf("%v", err)
	}
	return out
}

// commitTreeState puts p in the state its first commit needs and says whether to track it.
func commitTreeState(t fataler, top, p, state, target string) bool {
	switch state {
	case treeAbsent, treeUntracked, treeUntrackedLink:
		return false
	case treeLink:
		linkAt(t, top, p, target)
	default:
		writeFile(t, filepath.Join(top, p), "base:"+p)
	}
	return true
}

// changeTreeState makes p's uncommitted change and returns what a copy must hold for it, or "".
func changeTreeState(t fataler, top, p, state, target string) string {
	file := filepath.Join(top, p)
	switch state {
	case treeCommitted:
		return "base:" + p
	case treeEdited, treeStaged:
		writeFile(t, file, "work:"+p)
		if state == treeStaged {
			git(t, top, "add", "-f", "--", p)
		}
		return "work:" + p
	case treeDeleted:
		removeFile(t, file)
	case treeUntracked:
		writeFile(t, file, "new:"+p)
		if !treeIgnored(p) {
			return "new:" + p
		}
	case treeLink:
		link, err := os.Readlink(file)
		if err != nil {
			t.Fatalf("%v", err)
		}
		return "-> " + link
	case treeUntrackedLink:
		if link := linkAt(t, top, p, target); !treeIgnored(p) {
			return link
		}
	case treeFileBecameLink:
		removeFile(t, file)
		return linkAt(t, top, p, target)
	}
	return ""
}

func TestWorkTreeHoldsTheCurrentUnignoredFiles(t *testing.T) {
	isolateGitConfig(t)
	root := realTempDir(t)
	rapid.Check(t, func(t *rapid.T) {
		base, err := os.MkdirTemp(root, "")
		if err != nil {
			t.Fatalf("%v", err)
		}
		top, dst := filepath.Join(base, "top"), filepath.Join(base, "copy")
		rel := rapid.SampledFrom([]string{".", "a", "a/b"}).Draw(t, "unit")
		unit := filepath.Join(top, filepath.FromSlash(rel))
		if err := os.MkdirAll(unit, 0o755); err != nil {
			t.Fatalf("%v", err)
		}
		writeFile(t, filepath.Join(top, ".gitignore"), treeWorkIgnore)
		writeFile(t, filepath.Join(top, treeLinkTarget), "anchor")
		writeFile(t, filepath.Join(top, treeLinkTargetFolder, "in.txt"), "in")
		git(t, top, "init", "-q")
		add := []string{"add", "-f", "--", ".gitignore", treeLinkTarget, treeLinkTargetFolder}
		states, targets := map[string]string{}, map[string]string{}
		pool := treePool(rel)
		for _, p := range pool {
			states[p] = rapid.SampledFrom(treeStates).Draw(t, p)
			targets[p] = rapid.SampledFrom([]string{treeLinkTarget, treeLinkTargetFolder}).Draw(t, "target of "+p)
			if commitTreeState(t, top, p, states[p], targets[p]) {
				add = append(add, p)
			}
		}
		git(t, top, add...)
		git(t, top, "commit", "-qm", "base")
		want := map[string]string{".gitignore": treeWorkIgnore, treeLinkTarget: "anchor"}
		if rel == "." {
			want[treeLinkTargetFolder+"/in.txt"] = "in"
		}
		for _, p := range pool {
			if body := changeTreeState(t, top, p, states[p], targets[p]); body != "" && inWorkTree(rel, p) {
				want[p] = body
			}
		}
		before := readTree(t, top)

		if err := WorkTree(top, unit, dst); err != nil {
			t.Fatalf("WorkTree: %v", err)
		}
		if got := readTree(t, dst); !maps.Equal(got, want) {
			t.Fatalf("copy for unit %s = %q\nwant %q\nstates %q\na campaign runs in this copy, so it must hold the uncommitted code, and no ignored, deleted or sibling file", rel, got, want, states)
		}
		if after := readTree(t, top); !maps.Equal(after, before) {
			t.Fatalf("copying changed the work tree from %q to %q", before, after)
		}
	})
}

func TestWorkTreeKeepsFileModes(t *testing.T) {
	isolateGitConfig(t)
	top := realTempDir(t)
	modes := map[string]os.FileMode{"run.sh": 0o755, "plain.txt": 0o644, "svc/run.sh": 0o755, "svc/plain.txt": 0o644}
	for p, mode := range modes {
		writeFile(t, filepath.Join(top, p), p)
		if err := os.Chmod(filepath.Join(top, p), mode); err != nil {
			t.Fatal(err)
		}
	}
	git(t, top, "init", "-q")
	git(t, top, "add", "-A")
	for _, unit := range []string{".", "svc"} {
		dst := filepath.Join(t.TempDir(), "copy")
		if err := WorkTree(top, filepath.Join(top, unit), dst); err != nil {
			t.Fatalf("unit %s: %v", unit, err)
		}
		for p, mode := range modes {
			info, err := os.Stat(filepath.Join(dst, p))
			if err != nil {
				t.Fatalf("unit %s: %v", unit, err)
			}
			if executable := info.Mode()&0o100 != 0; executable != (mode&0o100 != 0) {
				t.Errorf("unit %s: %s has mode %v in the copy, want %v; a script a test runs must stay executable", unit, p, info.Mode(), mode)
			}
		}
	}
}

func TestWorkTreeOutsideARepositoryFails(t *testing.T) {
	isolateGitConfig(t)
	top := realTempDir(t)
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(top))
	writeFile(t, filepath.Join(top, "a.go"), "package a\n")
	if err := WorkTree(top, top, filepath.Join(t.TempDir(), "copy")); err == nil {
		t.Fatal("WorkTree outside a repository succeeded; the campaign would run in an empty copy and find no targets")
	}
}
