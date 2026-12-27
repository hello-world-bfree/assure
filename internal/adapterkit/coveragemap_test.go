package adapterkit

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"pgregory.net/rapid"

	"github.com/hello-world-bfree/assure/internal/adapterproto"
)

func coveredTarget() *rapid.Generator[CoveredTarget] {
	return rapid.Custom(func(t *rapid.T) CoveredTarget {
		return CoveredTarget{
			Path:         rapid.SampledFrom([]string{"a_test.go", "b/a_test.go", "é \"q\".go"}).Draw(t, "path"),
			Name:         rapid.SampledFrom([]string{"FuzzX", "TestY", "tests/t.py::test_x[1-<&>]"}).Draw(t, "name"),
			Kind:         rapid.SampledFrom([]string{"", adapterproto.SensitivityTarget}).Draw(t, "kind"),
			Lines:        rapid.MapOfN(repoPath(), rapid.SliceOfN(rapid.IntRange(1, 1<<31), 0, 5), 0, 3).Draw(t, "lines"),
			Failure:      rapid.OneOf(rapid.SampledFrom([]string{"", "boom\n\tat <x>\x00\x1b[31m\u2028"}), rapid.String()).Draw(t, "failure"),
			LinesUnknown: rapid.Bool().Draw(t, "lines unknown"),
		}
	})
}

func coverageUnit() *rapid.Generator[string] {
	return rapid.OneOf(rapid.SampledFrom([]string{".", "a", "a/b", "b", "/abs/a"}), repoPath())
}

func mustWriteCoverage(t fataler, dir, unit string, targets []CoveredTarget) {
	t.Helper()
	if err := WriteCoverage(dir, unit, targets); err != nil {
		t.Fatalf("WriteCoverage(%s, %q): %v", dir, unit, err)
	}
}

// onlyFile finds the file a write made, without assuming how it is named.
func onlyFile(t fataler, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("%v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("%s holds %v, want one cache file and no temporary file", dir, entries)
	}
	return filepath.Join(dir, entries[0].Name())
}

func checkAbsent(t fataler, dir, unit, why string) {
	t.Helper()
	if got, ok := ReadCoverage(dir, unit); ok || got != nil {
		t.Fatalf("ReadCoverage = %+v, %v for %s, want nil and false so the coverage is gathered again", got, ok, why)
	}
}

func subDir(t fataler, root string) string {
	t.Helper()
	dir, err := os.MkdirTemp(root, "")
	if err != nil {
		t.Fatalf("%v", err)
	}
	return dir
}

func TestCoverageRoundTripsPerUnit(t *testing.T) {
	root := t.TempDir()
	rapid.Check(t, func(t *rapid.T) {
		dir := filepath.Join(subDir(t, root), "not", "made yet")
		units := rapid.SliceOfNDistinct(coverageUnit(), 1, 3, rapid.ID).Draw(t, "units")
		want := map[string][]CoveredTarget{}
		for _, unit := range append(units, units[0]) {
			targets := rapid.SliceOfN(coveredTarget(), 0, 4).Draw(t, "targets")
			mustWriteCoverage(t, dir, unit, targets)
			want[unit] = targets
		}
		for unit, targets := range want {
			got, ok := ReadCoverage(dir, unit)
			if !ok || !reflect.DeepEqual(got, targets) {
				t.Fatalf("ReadCoverage(%q) = %#v, %v, want the last map written for that unit, %#v", unit, got, ok, targets)
			}
		}
	})
}

// A unit with no targets is a complete answer, and a target that fails before it runs a line has
// no coverage. Both must be cached, or every campaign on the commit gathers them again.
func TestCoverageKeepsNilTargetsAndLines(t *testing.T) {
	dir := t.TempDir()
	mustWriteCoverage(t, dir, "none", nil)
	if got, ok := ReadCoverage(dir, "none"); !ok || len(got) != 0 {
		t.Errorf("ReadCoverage = %+v, %v after writing no targets, want an empty map that is present", got, ok)
	}
	mustWriteCoverage(t, dir, "red", []CoveredTarget{{Path: "a_test.go", Name: "TestX", Failure: "boom"}})
	got, ok := ReadCoverage(dir, "red")
	if !ok || len(got) != 1 || got[0].Path != "a_test.go" || got[0].Name != "TestX" || got[0].Failure != "boom" || len(got[0].Lines) != 0 {
		t.Errorf("ReadCoverage = %+v, %v, want the failing target without lines", got, ok)
	}
}

func wrongShapes(t fataler, unit string) []string {
	u, err := json.Marshal(unit)
	if err != nil {
		t.Fatalf("%v", err)
	}
	shapes := []string{"", "null", "{}", "[]", `""`, "0", "not json", `{"targets":[]}`, `{"unit":` + string(u) + `}`}
	for _, targets := range []string{
		`null`, `{}`, `"x"`, `[null]`, `[{}]`, `[[]]`,
		`[{"name":"n","lines":{}}]`,
		`[{"path":"p","lines":{}}]`,
		`[{"path":"p","name":"n"}]`,
		`[{"path":"p","name":"n","lines":null}]`,
		`[{"path":"p","name":"n","lines":[1]}]`,
		`[{"path":"p","name":"n","lines":{"f":["1"]}}]`,
		`[{"path":"p","name":"n","lines":{}},{}]`,
	} {
		shapes = append(shapes, `{"unit":`+string(u)+`,"targets":`+targets+`}`)
	}
	return shapes
}

func TestDamagedCoverageIsAbsentUntilRewritten(t *testing.T) {
	root := t.TempDir()
	rapid.Check(t, func(t *rapid.T) {
		dir, unit := subDir(t, root), coverageUnit().Draw(t, "unit")
		targets := rapid.SliceOfN(coveredTarget(), 0, 3).Draw(t, "targets")
		checkAbsent(t, dir, unit, "a directory with no file")
		mustWriteCoverage(t, dir, unit, targets)
		file := onlyFile(t, dir)
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("%v", err)
		}
		length := rapid.OneOf(rapid.Just(len(data)-1), rapid.IntRange(0, len(data)-1)).Draw(t, "truncated to")
		for _, bad := range append(wrongShapes(t, unit), string(data[:length])) {
			writeFile(t, file, bad)
			checkAbsent(t, dir, unit, bad)
		}
		mustWriteCoverage(t, dir, unit, targets)
		if got, ok := ReadCoverage(dir, unit); !ok || !reflect.DeepEqual(got, targets) {
			t.Fatalf("ReadCoverage = %+v, %v after rewriting a damaged file, want %+v", got, ok, targets)
		}
	})
}

func TestCoverageOfAnotherUnitIsAbsent(t *testing.T) {
	root := t.TempDir()
	rapid.Check(t, func(t *rapid.T) {
		units := rapid.SliceOfNDistinct(coverageUnit(), 2, 2, rapid.ID).Draw(t, "units")
		dir, other := subDir(t, root), subDir(t, root)
		mustWriteCoverage(t, dir, units[0], []CoveredTarget{})
		file := onlyFile(t, dir)
		mustWriteCoverage(t, other, units[1], rapid.SliceOfN(coveredTarget(), 0, 2).Draw(t, "targets"))
		checkAbsent(t, other, units[0], "a directory holding only another unit's file")
		if err := os.Rename(onlyFile(t, other), file); err != nil {
			t.Fatalf("%v", err)
		}
		checkAbsent(t, dir, units[0], "a file that records unit "+units[1])
	})
}

func TestUnreadableCoverageIsAbsent(t *testing.T) {
	t.Run("directory in its place", func(t *testing.T) {
		dir := t.TempDir()
		mustWriteCoverage(t, dir, "u", nil)
		file := onlyFile(t, dir)
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(file, "x"), "x")
		checkAbsent(t, dir, "u", "a directory where the file belongs")
		if err := WriteCoverage(dir, "u", nil); err == nil {
			t.Error("WriteCoverage reported success without replacing the directory in its way")
		}
		onlyFile(t, dir)
	})
	t.Run("no permission", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root reads any file")
		}
		dir := t.TempDir()
		mustWriteCoverage(t, dir, "u", nil)
		if err := os.Chmod(onlyFile(t, dir), 0); err != nil {
			t.Fatal(err)
		}
		checkAbsent(t, dir, "u", "a file it may not read")
	})
}

func TestEmptyCoverageDirMeansNoCache(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	targets := []CoveredTarget{{Path: "a_test.go", Name: "TestX", Lines: map[string][]int{"a.go": {1}}}}
	mustWriteCoverage(t, "", "u", targets)
	entries, err := os.ReadDir(cwd)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("WriteCoverage without a directory wrote %v to the current one", entries)
	}
	mustWriteCoverage(t, ".", "u", targets)
	checkAbsent(t, "", "u", "no cache directory, with a cache file in the current one")
}

// FuzzReadCoverage: any bytes are absent or a map that can be written and read back.
func FuzzReadCoverage(f *testing.F) {
	for _, s := range wrongShapes(f, "u") {
		f.Add([]byte(s))
	}
	f.Add([]byte(`{"unit":"u","targets":[]}`))
	f.Add([]byte(`{"unit":"u","targets":[{"path":"p","name":"n","lines":{"f":[1,2]},"failure":"boom"}]}`))
	f.Add([]byte(`{"unit":"u","targets":[{"path":"p","name":"n","lines":{},"lines_unknown":true,"failure":"boom"}]}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		dir := t.TempDir()
		mustWriteCoverage(t, dir, "u", nil)
		if err := os.WriteFile(onlyFile(t, dir), data, 0o644); err != nil {
			t.Fatal(err)
		}
		got, ok := ReadCoverage(dir, "u")
		if !ok {
			return
		}
		mustWriteCoverage(t, dir, "u", got)
		if again, ok := ReadCoverage(dir, "u"); !ok || !reflect.DeepEqual(again, got) {
			t.Fatalf("read %#v from %q, then %#v, %v after writing it back", got, data, again, ok)
		}
	})
}
