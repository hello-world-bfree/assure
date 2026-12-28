package scratch

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"pgregory.net/rapid"
)

func mustNew(t interface{ Fatal(...any) }, root string) *Dir {
	d, err := New(root)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func write(t interface{ Fatal(...any) }, path string, size int) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, size), 0o644); err != nil {
		t.Fatal(err)
	}
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func entries(t interface{ Fatal(...any) }, dir string) []string {
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, e := range es {
		names = append(names, e.Name())
	}
	return names
}

func TestNewMakesDistinctEmptyDirectoriesUnderRoot(t *testing.T) {
	root := t.TempDir()
	seen := map[string]bool{}
	for range 20 {
		d := mustNew(t, root)
		t.Cleanup(func() { _ = d.Remove() })
		if filepath.Dir(d.Path) != root || seen[d.Path] {
			t.Fatalf("got %s; want a new directory directly under %s", d.Path, root)
		}
		seen[d.Path] = true
		if got := entries(t, d.Path); len(got) != 0 {
			t.Fatalf("a new directory holds %v", got)
		}
	}
}

func TestNewFailsWithoutARoot(t *testing.T) {
	if d, err := New(filepath.Join(t.TempDir(), "absent")); err == nil {
		t.Fatalf("got %s for a root that does not exist", d.Path)
	}
}

func TestEnvPointsEveryTemporaryDirectoryVariableAtTheDirectory(t *testing.T) {
	d := mustNew(t, t.TempDir())
	t.Cleanup(func() { _ = d.Remove() })
	want := []string{"GOTMPDIR=" + d.Path, "TEMP=" + d.Path, "TMP=" + d.Path, "TMPDIR=" + d.Path}
	if got := slices.Sorted(slices.Values(d.Env())); !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// A Go module cache looks like this: neither its files nor its directories are writable.
func readOnlyTree(t *testing.T, dir string) {
	t.Helper()
	write(t, filepath.Join(dir, "mod", "a", "b", "f"), 1)
	write(t, filepath.Join(dir, "mod", "a", "c", "f"), 1)
	for _, p := range []string{"mod/a/b/f", "mod/a/c/f", "mod/a/b", "mod/a/c", "mod/a", "mod", "."} {
		if err := os.Chmod(filepath.Join(dir, filepath.FromSlash(p)), 0o500); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRemoveDeletesReadOnlyTreesAndNothingTheyLinkTo(t *testing.T) {
	t.Parallel()
	root, outside := t.TempDir(), t.TempDir()
	write(t, filepath.Join(outside, "kept"), 1)
	if err := os.Chmod(outside, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(outside, 0o700) })
	other, d := mustNew(t, root), mustNew(t, root)
	t.Cleanup(func() { _ = other.Remove() })
	if err := os.Symlink(outside, filepath.Join(d.Path, "link")); err != nil {
		t.Skip(err)
	}
	readOnlyTree(t, d.Path)
	if err := d.Remove(); err != nil {
		t.Error(err)
	}
	if got := entries(t, root); !slices.Equal(got, []string{filepath.Base(other.Path)}) {
		t.Errorf("the root holds %v; want only the other directory, %s", got, other.Path)
	}
	info, err := os.Stat(outside)
	if err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(outside, "kept")) || info.Mode().Perm() != 0o500 {
		t.Errorf("a directory that a link points to was changed: mode %v, holds %v", info.Mode(), entries(t, outside))
	}
}

func TestExceedsComparesTheFilesTotalSizeWithTheLimit(t *testing.T) {
	root := t.TempDir()
	big := filepath.Join(t.TempDir(), "big")
	write(t, big, 1<<20)
	rapid.Check(t, func(rt *rapid.T) {
		d := mustNew(rt, root)
		defer func() { _ = d.Remove() }()
		var total int64
		for name, size := range rapid.MapOfN(
			rapid.SampledFrom([]string{"a", "b", "d/a", "d/b", "d/e/a", "z/a"}),
			rapid.OneOf(rapid.Just(0), rapid.Just(1), rapid.IntRange(0, 9000)), 0, 6).Draw(rt, "files") {
			write(rt, filepath.Join(d.Path, filepath.FromSlash(name)), size)
			total += int64(size)
		}
		if rapid.Bool().Draw(rt, "link") {
			_ = os.Symlink(big, filepath.Join(d.Path, "link"))
		}
		delta := rapid.OneOf(rapid.SampledFrom([]int64{-1, 0, 1}), rapid.Int64Range(-20_000, 20_000)).Draw(rt, "delta")
		limit := max(total+delta, 0)
		if got := d.Exceeds(limit); got != (total > limit) {
			rt.Fatalf("Exceeds(%d) = %v for %d bytes of files", limit, got, total)
		}
	})
}

func TestExceedsOfARemovedDirectoryIsFalse(t *testing.T) {
	d := mustNew(t, t.TempDir())
	if err := d.Remove(); err != nil {
		t.Fatal(err)
	}
	if d.Exceeds(0) {
		t.Fatal("a removed directory holds more than 0 bytes")
	}
}

func TestRootIsTheNamedDirectoryElseOneOnDisk(t *testing.T) {
	named := t.TempDir()
	t.Setenv("ASSURE_TMPDIR", named)
	if got := Root(); got != named {
		t.Errorf("got %s, want %s from ASSURE_TMPDIR", got, named)
	}
	t.Setenv("ASSURE_TMPDIR", "")
	if got, want := Root(), firstWritable("/var/tmp", os.TempDir()); got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestFirstWritable(t *testing.T) {
	dir := t.TempDir()
	if got := firstWritable(dir, "other"); got != dir {
		t.Errorf("got %s, want %s", got, dir)
	}
	if left, err := os.ReadDir(dir); err != nil || len(left) > 0 {
		t.Errorf("the check left %v (%v)", left, err)
	}
	if got := firstWritable(filepath.Join(dir, "missing"), "other"); got != "other" {
		t.Errorf("got %s for a directory that cannot be used, want the other one", got)
	}
}

func snapshot(t interface{ Fatal(...any) }, root string) []string {
	paths := []string{}
	err := filepath.WalkDir(root, func(p string, _ fs.DirEntry, err error) error {
		paths = append(paths, p)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return paths
}
