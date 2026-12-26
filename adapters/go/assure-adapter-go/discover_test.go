package main

import (
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/hello-world-bfree/assure/internal/adapterkit"
)

// testDecl is one declaration of a generated test file. %s stands for the qualifier rapid's
// functions have under the file's import.
type testDecl struct {
	src    string
	target func(rapidImport) bool
}

type rapidImport struct {
	spec, qualifier string
	imported        bool
}

func always(rapidImport) bool    { return true }
func never(rapidImport) bool     { return false }
func ifRapid(i rapidImport) bool { return i.imported }

// An unqualified Check is rapid's only under a dot import.
func ifDot(i rapidImport) bool { return i.imported && i.qualifier == "" }

// Each src also takes the declaration's number. Two declarations with one number can share a name.
var testDecls = []testDecl{
	{"func Fuzz_%[2]d(f *testing.F) { f.Fuzz(func(t *testing.T, b []byte) {}) }", always},
	{"func FuzzÉ%[2]d(f *testing.F) {}", always},
	{"func Fuzzy%[2]d(f *testing.F) {}", never},
	{"func Fuzz_%[2]d(t *testing.T) {}", never},
	{"func Fuzz_%[2]d(f *testing.F, n int) {}", never},
	{"func (s suite) Fuzz_%[2]d(f *testing.F) {}", never},
	{"func fuzz%[2]d(f *testing.F) {}", never},
	{"func Test_%[2]d(t *testing.T) { %[1]sCheck(t, func(*%[1]sT) {}) }", ifRapid},
	{"func Test_%[2]d(t *testing.T) { t.Run(\"x\", %[1]sMakeCheck(func(*%[1]sT) {})) }", ifRapid},
	{"func Test_%[2]d(t *testing.T) { for range 3 { if true { t.Run(\"x\", func(t *testing.T) { %[1]sCheck(t, nil) }) } } }", ifRapid},
	{"func Test_%[2]d(t *testing.T) { println(1); defer %[1]sCheck(t, nil); println(2) }", ifRapid},
	{"func Test_%[2]d(t *testing.T) { Check(t, nil) }", ifDot},
	{"func Testing%[2]d(t *testing.T) { %[1]sCheck(t, nil) }", never},
	{"func Test_%[2]d(t *testing.T) { println(1) }", never},
	{"func Test_%[2]d(t *testing.T) { helper(t) /* %[1]sCheck(t, nil) */ }", never},
	{"func Test_%[2]d(t *testing.T) { println(\"%[1]sCheck(t, nil)\") }", never},
	{"func Test_%[2]d(t *testing.T) { %[1]sCustom(nil) }", never},
	{"func Test_%[2]d(t *testing.T) { other.Check(t, nil) }", never},
	{"func Test_%[2]d(t *testing.T) { t.Check(nil); s.%[1]sCheck(nil) }", never},
	{"func helper%[2]d(t *testing.T) { %[1]sCheck(t, nil) }", never},
	{"func (s suite) Test_%[2]d(t *testing.T) { %[1]sCheck(t, nil) }", never},
}

// syntaxErrors each break the file they are inserted in, as a line of their own. The last three hide
// all the text that follows them from the parser, or part of it.
var syntaxErrors = []string{
	"x := 1", "\x00", "func FuzzBad(f *testing.F) { ( }", "func TestBad(t *testing.T) { if { }",
	"func FuzzBad(f *testing.F) {", "func (", "`", "/*",
}

func TestCandidateNames(t *testing.T) {
	imports := []rapidImport{
		{`import "pgregory.net/rapid"`, "rapid.", true},
		{`import rapid "pgregory.net/rapid"`, "rapid.", true},
		{`import prop "pgregory.net/rapid"`, "prop.", true},
		{"import prop `pgregory.net/rapid`", "prop.", true},
		{`import . "pgregory.net/rapid"`, "", true},
		{`import "example.com/rapid"`, "rapid.", false},
		{`import prop "example.com/pgregory.net/rapid"`, "prop.", false},
		{"", "", false},
	}
	rapid.Check(t, func(t *rapid.T) {
		imp := rapid.SampledFrom(imports).Draw(t, "import")
		header := "package p\n\nimport \"testing\"\n" + imp.spec + "\n"
		var decls, want []string
		for _, d := range rapid.SliceOfN(rapid.SampledFrom(testDecls), 0, 8).Draw(t, "decls") {
			// The indexed verbs always appear, since fmt reports unused arguments.
			number := fmt.Sprint(rapid.IntRange(0, 3).Draw(t, "number"))
			decl := strings.ReplaceAll(strings.ReplaceAll(d.src, "%[1]s", imp.qualifier), "%[2]d", number)
			decls = append(decls, decl)
			if d.target(imp) {
				name, _, _ := strings.Cut(strings.TrimPrefix(decl, "func "), "(")
				if !slices.Contains(want, name) {
					want = append(want, name)
				}
			}
		}
		src := header + strings.Join(decls, "\n") + "\n"
		if got := candidateNames([]byte(src)); !slices.Equal(got, want) {
			t.Fatalf("candidates %v, want %v, in\n%s", got, want, src)
		}

		at := rapid.IntRange(0, len(decls)).Draw(t, "error before")
		broken := slices.Insert(slices.Clone(decls), at, rapid.SampledFrom(syntaxErrors).Draw(t, "error"))
		src = header + strings.Join(broken, "\n") + "\n"
		got := candidateNames([]byte(src))
		// The broken function may be listed too.
		got = slices.DeleteFunc(got, func(name string) bool { return name == "FuzzBad" || name == "TestBad" })
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Fatalf("candidates %q, want each of %q once, whichever side of the syntax error it is on, in\n%s", got, want, src)
		}
	})
}

func TestCandidateNamesOfAnyText(t *testing.T) {
	src := "package p\n\nimport \"testing\"\n\nimport r \"pgregory.net/rapid\"\n\nfunc FuzzA(f *testing.F) { f.Fuzz(nil) }\n\nfunc TestB(t *testing.T) { r.Check(t, nil) }\n"
	rapid.Check(t, func(t *rapid.T) {
		at := rapid.IntRange(0, len(src)).Draw(t, "at")
		to := rapid.IntRange(at, len(src)).Draw(t, "to")
		text := src[:at] + rapid.String().Draw(t, "insert") + src[to:]
		// It returns: one unreadable test file must not end the campaign.
		candidateNames([]byte(text))
	})
}

// The parser recovers from this error, but by default stops at the eleventh.
func TestCandidateNamesAfterManyErrors(t *testing.T) {
	src := "package p\n\nimport \"testing\"\n\nfunc FuzzFirst(f *testing.F) {\n" + strings.Repeat("\tif {\n\t}\n", 30) + "}\n\nfunc FuzzLast(f *testing.F) {}\n"
	if got := candidateNames([]byte(src)); !slices.Equal(got, []string{"FuzzFirst", "FuzzLast"}) {
		t.Fatalf("candidates %v; a target left out here is missing from the report", got)
	}
}

func TestReachesNeedsAScopedLine(t *testing.T) {
	path := rapid.SampledFrom([]string{"a.go", "a/a.go"})
	line := rapid.IntRange(1, 12)
	rapid.Check(t, func(t *rapid.T) {
		target := adapterkit.CoveredTarget{Path: "x_test.go", Name: "TestX",
			Lines: rapid.MapOfN(path, rapid.SliceOfNDistinct(line, 1, 4, rapid.ID[int]), 0, 3).Draw(t, "lines")}
		var scope adapterkit.Scope
		scoped := map[string]bool{}
		for range rapid.IntRange(0, 2).Draw(t, "entries") {
			e := adapterkit.ScopeEntry{Path: path.Draw(t, "path")}
			lo, hi := 1, 12
			if rapid.IntRange(0, 4).Draw(t, "ranged") > 0 {
				lo = line.Draw(t, "from")
				hi = rapid.IntRange(lo, min(lo+2, 12)).Draw(t, "to")
				e.Ranges = [][2]int{{lo, hi}}
			}
			for l := lo; l <= hi; l++ {
				scoped[fmt.Sprint(e.Path, ":", l)] = true
			}
			scope = append(scope, e)
		}
		want := false
		for p, lines := range target.Lines {
			for _, l := range lines {
				want = want || scoped[fmt.Sprint(p, ":", l)]
			}
		}
		if got := target.Reaches(scope); got != want {
			t.Fatalf("target runs %v, scope %v: reaches = %v", target.Lines, scope, got)
		}
	})
}

func TestNextChecksAimsForAQuarterOfTheTimeLeft(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		checks := rapid.IntRange(1, maxChecks).Draw(t, "checks")
		took := time.Duration(rapid.Int64Range(0, int64(10*time.Minute)).Draw(t, "took"))
		left := time.Duration(rapid.Int64Range(-int64(time.Second), int64(10*time.Minute)).Draw(t, "left"))
		next := nextChecks(checks, took, left)
		if next < 1 || next > maxChecks {
			t.Fatalf("next round has %d checks; rapid needs at least 1 and gives up past %d", next, maxChecks)
		}
		if next == 1 || next == maxChecks || took < time.Microsecond {
			return
		}
		each := float64(took) / float64(checks)
		if aim := float64(left) / 4; float64(next)*each > aim+1 || float64(next+1)*each < aim-1 {
			t.Fatalf("%d checks took %s with %s left; %d more take %s, not a quarter of that", checks, took, left, next, time.Duration(float64(next)*each))
		}
	})
	if got := nextChecks(100, time.Second, 40*time.Second); got != 1000 {
		t.Fatalf("100 checks a second and 40 seconds left give %d checks, want 1000", got)
	}
	if got := nextChecks(maxChecks, time.Microsecond, time.Hour); got != maxChecks {
		t.Fatalf("a fast property gives %d checks, want the cap", got)
	}
	if got := nextChecks(1, time.Hour, time.Second); got != 1 {
		t.Fatalf("a slow property gives %d checks, want 1", got)
	}
}

func TestGoTestCommandSurvivesTheShell(t *testing.T) {
	seg := rapid.OneOf(rapid.SampledFrom([]string{"a", "it's", "a b", "$HOME", "x;y", "é", "-n", "a*"}), rapid.StringMatching(`[a-z]{1,4}`))
	rapid.Check(t, func(t *rapid.T) {
		dirs := rapid.SliceOfN(seg, 0, 2)
		modSegs, pkgSegs := dirs.Draw(t, "module"), dirs.Draw(t, "package")
		mod, file := strings.Join(modSegs, "/"), strings.Join(append(slices.Concat(modSegs, pkgSegs), "x_test.go"), "/")
		want := []string{"test", "-run", "^TestX$", "./" + strings.Join(pkgSegs, "/")}
		if len(pkgSegs) == 0 {
			want[3] = "."
		}
		if mod == "" {
			mod = "."
		} else {
			want = append([]string{"-C", mod}, want...)
		}
		args := rapid.SliceOfN(rapid.SampledFrom([]string{"-rapid.failfile=/tmp/it's a file", "-rapid.seed=7", "-fuzz=^X$"}), 0, 2).Draw(t, "args")
		cmd := goTest(readyTarget{goTarget: goTarget{path: file, name: "TestX"}, mod: mod}, "^TestX$", args...)
		out, err := exec.Command("sh", "-c", `go() { printf '%s\n' "$@"; }`+"\n"+cmd).CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", cmd, err, out)
		}
		if got := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n"); !slices.Equal(got, append(want, args...)) {
			t.Fatalf("%s\npasses go %q, want %q", cmd, got, append(want, args...))
		}
	})
}

func TestFailedOutputKeepsTheFailingCase(t *testing.T) {
	text := rapid.StringMatching(`[a-z:= ]{0,12}(\n[a-z:= ]{0,12}){0,3}`)
	rapid.Check(t, func(t *rapid.T) {
		before, body, after := text.Draw(t, "before"), text.Draw(t, "body"), text.Draw(t, "after")
		whole := before + "\nFailed test output:\n" + body + "\n--- FAIL: TestX (0.00s)\n" + after
		want := strings.TrimSpace(body)
		if want == "" {
			want = strings.TrimSpace(whole)
		}
		if got := failedOutput([]byte(whole)); got != want {
			t.Fatalf("got %q, want %q, from %q", got, want, whole)
		}
		// The schema rejects an empty counterexample.
		if got := failedOutput([]byte(before)); got == "" || strings.TrimSpace(before) != "" && got != strings.TrimSpace(before) {
			t.Fatalf("got %q from %q, which rapid did not print", got, before)
		}
	})
}

// Tests of code generators hold Go source in raw strings, where a line can start with func too.
func TestCandidateNamesAfterAnErrorIgnoresRawStrings(t *testing.T) {
	src := "package p\n\nimport \"testing\"\nimport \"pgregory.net/rapid\"\n\nfunc (\n\n" +
		"func TestA(t *testing.T) {\n\tsrc := `package x\n\nfunc FuzzFake(f *testing.F) {}\n`\n\trapid.Check(t, func(t *rapid.T) { use(src) })\n}\n\n" +
		"func FuzzZ(f *testing.F) {}\n"
	if got := candidateNames([]byte(src)); !slices.Equal(got, []string{"TestA", "FuzzZ"}) {
		t.Fatalf("candidates %v, want TestA and FuzzZ", got)
	}
}
