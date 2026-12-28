//go:build unix

package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

const (
	panicLine = "panic: error, this is temporary"
	traceLine = "goroutine 7 [running]:"
	copyFails = "echo '" + panicLine + "'; echo; echo '" + traceLine + "'; exit 2\n"
)

func needPermissions(t *testing.T) {
	t.Helper()
	if os.Getuid() == 0 {
		t.Skip("root reads and writes past permission bits")
	}
}

// lockableDir is a temporary directory whose permissions are restored before the test deletes it.
func lockableDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Cleanup(func() {
		err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
			if err == nil && e.IsDir() {
				err = os.Chmod(p, 0o755)
			}
			return err
		})
		if err != nil {
			t.Errorf("restore permissions: %v", err)
		}
	})
	return dir
}

// entry is a file, a directory, or, with link set, a symlink.
type entry struct {
	path string
	mode fs.FileMode
	link string
}

func (e entry) copied() bool { return e.link == "" }

// buildTree makes the entries in order, then sets their modes from the last to the first.
func buildTree(t interface{ Fatal(...any) }, root string, entries []entry) {
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, e := range entries {
		p := filepath.Join(root, e.path)
		switch {
		case e.link != "":
			must(os.Symlink(e.link, p))
		case e.mode.IsDir():
			must(os.MkdirAll(p, 0o755))
		default:
			must(os.WriteFile(p, []byte("x"), 0o644))
		}
	}
	for _, e := range slices.Backward(entries) {
		if e.link == "" {
			must(os.Chmod(filepath.Join(root, e.path), e.mode.Perm()))
		}
	}
}

func dirEntry(path string, mode fs.FileMode) entry { return entry{path: path, mode: mode | fs.ModeDir} }

// checkBlame checks the error for a failed copy of root when offenders, in walk order, stop it.
func checkBlame(t interface {
	Helper()
	Fatalf(string, ...any)
}, err error, root string, offenders []string,
) {
	t.Helper()
	if err == nil {
		t.Fatalf("no error although gremlins failed")
	}
	msg := err.Error()
	if len(offenders) == 0 {
		if !strings.Contains(msg, panicLine) || !strings.Contains(msg, traceLine) {
			t.Fatalf("nothing stops the copy, so the original output is the only evidence and must be in the error:\n%s", msg)
		}
		return
	}
	if strings.Contains(msg, "goroutine") {
		t.Fatalf("the error holds the goroutine trace:\n%s", msg)
	}
	for i, o := range offenders {
		p := filepath.Join(root, o)
		if named := strings.Contains(msg, p+":") || strings.Contains(msg, p+" "); named != (i == 0) {
			t.Fatalf("%s named: %v; want only the first of %q named:\n%s", p, named, offenders, msg)
		}
	}
	more := fmt.Sprintf("and %d more", len(offenders)-1)
	if counted := strings.Contains(msg, " more"); counted != (len(offenders) > 1) || counted && !strings.Contains(msg, more) {
		t.Fatalf("the error must count the %d other paths of %q:\n%s", len(offenders)-1, offenders, msg)
	}
	if !strings.Contains(msg, "chmod -R u+rwX") || !slices.Contains(strings.Fields(msg), root) {
		t.Fatalf("the error lacks the chmod remedy or the module root %s:\n%s", root, msg)
	}
}

func TestCopyPanicNamesWhatStopsTheCopy(t *testing.T) {
	needPermissions(t)
	narrowPath(t, nil, map[string]string{"gremlins": copyFails})
	for _, c := range []struct {
		name      string
		entries   []entry
		offenders []string
	}{
		{"unreadable file", []entry{{path: "f", mode: 0o200}}, []string{"f"}},
		{"unreadable directory", []entry{dirEntry("d", 0o300)}, []string{"d"}},
		{"directory without any permission", []entry{dirEntry("d", 0), {path: "d/f", mode: 0o644}}, []string{"d"}},
		{"read-only directory with a file", []entry{dirEntry("d", 0o555), {path: "d/f", mode: 0o644}}, []string{"d"}},
		{"read-only directory with a directory", []entry{dirEntry("d", 0o555), dirEntry("d/e", 0o755)}, []string{"d"}},
		{"read-only directory with a link before a file", []entry{dirEntry("d", 0o555), {path: "d/a", link: "gone"}, {path: "d/f", mode: 0o644}}, []string{"d"}},
		{"two", []entry{{path: "a", mode: 0}, {path: "b", mode: 0o644}, dirEntry("z", 0)}, []string{"a", "z"}},
		{"unreadable directory before a file", []entry{dirEntry("a", 0), {path: "z", mode: 0}}, []string{"a", "z"}},
		{"three", []entry{{path: "a", mode: 0}, dirEntry("b", 0o555), {path: "b/f", mode: 0}}, []string{"a", "b", "b/f"}},
		{"empty read-only directory", []entry{dirEntry("d", 0o555)}, nil},
		{"read-only directory with links only", []entry{dirEntry("d", 0o555), {path: "d/dangling", link: "gone"}, {path: "d/dir", link: ".."}, {path: "d/file", link: "../go.mod"}}, nil},
		{"0600 directory with links only", []entry{dirEntry("d", 0o600), {path: "d/a", link: "gone"}, {path: "d/b", link: ".."}}, []string{"d"}},
		{"0400 directory with a link only", []entry{dirEntry("d", 0o400), {path: "d/a", link: "gone"}}, []string{"d"}},
		{"0500 directory with a link only", []entry{dirEntry("d", 0o500), {path: "d/a", link: "gone"}}, nil},
		{"empty 0600 and 0400 directories", []entry{dirEntry("d", 0o600), dirEntry("e", 0o400)}, nil},
		{"dangling link", []entry{{path: "l", link: "gone"}}, nil},
		{"link to an unreadable file outside the module", []entry{{path: "../locked", mode: 0}, {path: "l", link: "../locked"}}, nil},
		{"read-only file", []entry{{path: "f", mode: 0o444}}, nil},
		{"read-only module root", []entry{dirEntry(".", 0o555)}, nil},
	} {
		for _, pkg := range []string{".", "pkg/deep"} {
			t.Run(c.name+" from "+pkg, func(t *testing.T) {
				root := filepath.Join(lockableDir(t), "mod")
				writeFiles(t, root, map[string]string{"go.mod": "module example.com/m\n", "pkg/deep/a.go": "package deep\n"})
				buildTree(t, root, c.entries)
				dir := filepath.Join(root, pkg)
				_, err := unleash(dir, "", dir, t.TempDir(), "1")
				checkBlame(t, err, root, c.offenders)
			})
		}
	}
}

// A directory that can be listed but not entered hides its files as well, so only the first path is checked.
func TestCopyPanicNamesDirectoryWithoutExecute(t *testing.T) {
	needPermissions(t)
	narrowPath(t, nil, map[string]string{"gremlins": copyFails})
	root := lockableDir(t)
	writeFiles(t, root, map[string]string{"go.mod": "module example.com/m\n"})
	buildTree(t, root, []entry{dirEntry("d", 0o600), {path: "d/f", mode: 0o644}})
	_, err := unleash(root, "", root, t.TempDir(), "1")
	if err == nil || !strings.Contains(err.Error(), filepath.Join(root, "d")+" ") {
		t.Fatalf("error %v does not name the directory without owner execute", err)
	}
}

// drawTree draws what is in the directory at rel and returns the paths that stop a copy, as the rule gives
// them: unreadable files and directories, directories that cannot be entered but hold anything, and directories
// that cannot be filled but hold something copied.
func drawTree(t *rapid.T, rel string, depth int) (entries []entry, offenders []string) {
	names := rapid.SliceOfNDistinct(rapid.SampledFrom([]string{"a", "b", "b.x", "q", "z"}), 0, 3, rapid.ID[string]).Draw(t, "names in "+rel)
	for _, name := range names {
		p := filepath.Join(rel, name)
		switch kind := rapid.SampledFrom([]string{"file", "dir", "link"}).Draw(t, p); {
		case kind == "link":
			entries = append(entries, entry{path: p, link: rapid.SampledFrom([]string{"gone", ".", "/"}).Draw(t, p+" target")})
		case kind == "file" || depth == 0:
			mode := rapid.SampledFrom([]fs.FileMode{0o644, 0o444, 0o400, 0o200, 0}).Draw(t, p+" mode")
			entries = append(entries, entry{path: p, mode: mode})
			if mode&0o400 == 0 {
				offenders = append(offenders, p)
			}
		default:
			mode := rapid.SampledFrom([]fs.FileMode{0o755, 0o700, 0o555, 0o500, 0o600, 0o400, 0o300, 0o100, 0}).Draw(t, p+" mode")
			below, stops := drawTree(t, p, depth-1)
			if mode&0o500 == 0o400 {
				// How many paths behind such a directory to count is not specified, so it holds links or nothing.
				below = slices.DeleteFunc(below, func(e entry) bool { return e.copied() || filepath.Dir(e.path) != p })
				stops = nil
			}
			entries = append(append(entries, dirEntry(p, mode)), below...)
			holds := slices.ContainsFunc(below, func(e entry) bool { return e.copied() && filepath.Dir(e.path) == p })
			switch {
			case mode&0o400 == 0, mode&0o100 == 0 && len(below) > 0:
				offenders = append(offenders, p)
			case mode&0o200 == 0 && holds:
				offenders = append(append(offenders, p), stops...)
			default:
				offenders = append(offenders, stops...)
			}
		}
	}
	return entries, offenders
}

func TestCopyPanicBlamesExactlyWhatStopsTheCopy(t *testing.T) {
	needPermissions(t)
	narrowPath(t, nil, map[string]string{"gremlins": copyFails})
	base, out := lockableDir(t), t.TempDir()
	rapid.Check(t, func(t *rapid.T) {
		root, err := os.MkdirTemp(base, "mod-")
		if err != nil {
			t.Fatal(err)
		}
		entries, offenders := drawTree(t, ".", 2)
		slices.SortFunc(offenders, func(a, b string) int { return slices.Compare(strings.Split(a, "/"), strings.Split(b, "/")) })
		rootMode := rapid.SampledFrom([]fs.FileMode{0o755, 0o555}).Draw(t, "root mode")
		buildTree(t, root, append([]entry{dirEntry(".", rootMode), {path: "go.mod", mode: 0o644}, dirEntry("pkg", 0o755), {path: "pkg/a.go", mode: 0o644}}, entries...))
		dir := filepath.Join(root, rapid.SampledFrom([]string{".", "pkg"}).Draw(t, "package"))
		_, err = unleash(dir, "", dir, out, "1")
		checkBlame(t, err, root, offenders)
	})
}

func TestGremlinsFailureKeepsItsOutput(t *testing.T) {
	needPermissions(t)
	for _, c := range []struct {
		name, gomod, stub, want string
	}{
		{"another failure beside an unreadable file", "go.mod", "echo 'coverage failed'; exit 1\n", "coverage failed"},
		{"another panic beside an unreadable file", "go.mod", "echo 'panic: index out of range'; exit 2\n", "panic: index out of range"},
		{"copy panic without a module", "other", copyFails, traceLine},
	} {
		t.Run(c.name, func(t *testing.T) {
			narrowPath(t, nil, map[string]string{"gremlins": c.stub})
			dir := lockableDir(t)
			writeFiles(t, dir, map[string]string{c.gomod: "module example.com/m\n"})
			buildTree(t, dir, []entry{{path: "locked", mode: 0}})
			_, err := unleash(dir, "", dir, t.TempDir(), "1")
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %v lacks the gremlins output %q", err, c.want)
			}
		})
	}
}

// The real Gremlins ties the panic text, and the paths that are and are not blamed, to what its copy does.
func TestRealGremlinsCopyPanicIsExplained(t *testing.T) {
	needGremlins(t)
	needPermissions(t)
	harmless := []entry{
		dirEntry(".", 0o555), dirEntry("empty", 0o555), dirEntry("empty600", 0o600), dirEntry("links", 0o555),
		{path: "links/dangling", link: "gone"}, {path: "links/file", link: "../go.mod"},
	}
	for _, c := range []struct {
		name     string
		entries  []entry
		offender string
	}{
		{"harmless", harmless, ""},
		{"unreadable file", []entry{{path: "locked", mode: 0}}, "locked"},
		{"unreadable directory", []entry{dirEntry("locked", 0)}, "locked"},
		{"read-only directory with a file", []entry{dirEntry("locked", 0o555), {path: "locked/f", mode: 0o644}}, "locked"},
		{"0600 directory with a link only", []entry{dirEntry("locked", 0o600), {path: "locked/l", link: "gone"}}, "locked"},
		{"0400 directory with a link only", []entry{dirEntry("locked", 0o400), {path: "locked/l", link: "gone"}}, "locked"},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := lockableDir(t)
			t.Setenv("TMPDIR", lockableDir(t)) // a panic leaves the partial copy there
			writeFiles(t, root, map[string]string{"go.mod": "module example.com/m\n\ngo 1.26\n", "a/a.go": boundarySrc, "a/a_test.go": boundaryTest})
			buildTree(t, root, c.entries)
			dir := filepath.Join(root, "a")
			data, err := unleash(dir, "", dir, t.TempDir(), "1")
			if c.offender != "" {
				checkBlame(t, err, root, []string{c.offender})
				return
			}
			if err != nil {
				t.Fatalf("Gremlins cannot copy a module that the adapter would call copyable: %v", err)
			}
			if !strings.Contains(string(data), "KILLED") {
				t.Fatalf("report %s has no tested mutant, so no worker needed a copy of the module", data)
			}
		})
	}
}

func TestGoWrapperFindsModuleInParent(t *testing.T) {
	top := t.TempDir()
	writeFiles(t, top, map[string]string{
		"go.mod": "module example.com/outer\n", "a/b/x": "",
		"in/go.mod": "module example.com/inner\n", "in/c/d/x": "",
	})
	for dir, want := range map[string]string{
		".": "outer", "a": "outer", "a/b": "outer", "in": "inner", "in/c": "inner", "in/c/d": "inner",
	} {
		env, cleanup, err := goWrapperEnv(filepath.Join(top, dir))
		if err != nil {
			t.Fatalf("%s: %v", dir, err)
		}
		cleanup()
		if !slices.Contains(env, "ASSURE_GO_MODULE=example.com/"+want) {
			t.Fatalf("%s: environment %q; want the nearest go.mod's module, example.com/%s", dir, env, want)
		}
	}
}

func TestGoWrapperWithoutModuleFails(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a", "b")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	_, _, err := goWrapperEnv(dir)
	if want := "no go.mod in or above " + dir; err == nil || err.Error() != want {
		t.Fatalf("error %v, want %q", err, want)
	}
}
