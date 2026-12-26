package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/hello-world-bfree/assure/internal/adapterkit"
)

// program lays out nested code line by line, and notes for each line whether a function that ran
// executed it.
type program struct {
	f         istanbulFile
	line      int
	functions int
	ran       map[int]bool
	either    map[int]bool // the lines of a nested function that belong to the code around it as well
}

func span(start, end int) istanbulRange {
	zero := 0
	return istanbulRange{Start: istanbulPos{Line: start, Column: &zero}, End: istanbulPos{Line: end}}
}

func (p *program) statement(start, count int) {
	id := strconv.Itoa(len(p.f.StatementMap))
	p.f.StatementMap[id], p.f.S[id] = span(start, p.line-1), count
}

// block draws statements that run only if live holds. inside is false for a module's own statements.
func (p *program) block(t *rapid.T, depth int, live, inside bool) {
	for range rapid.IntRange(1, 3).Draw(t, "statements") {
		start := p.line
		runs := live && rapid.Bool().Draw(t, "runs")
		count := 0
		if runs {
			count = rapid.IntRange(1, 3).Draw(t, "count")
		}
		kind := rapid.SampledFrom([]string{"plain", "branch", "function"}).Draw(t, "kind")
		if depth == 0 {
			kind = "plain"
		}
		own := func(lines int) {
			for range lines {
				p.ran[p.line] = p.ran[p.line] || runs && inside
				p.line++
			}
		}
		switch kind {
		case "plain":
			own(rapid.IntRange(1, 3).Draw(t, "lines"))
		case "branch":
			own(1)
			p.block(t, depth-1, runs, inside)
			own(1)
		case "function":
			// A declaration of its own, whose closing line is no statement's.
			called := runs && rapid.Bool().Draw(t, "called")
			id := strconv.Itoa(p.functions)
			p.functions++
			head := rapid.IntRange(1, 2).Draw(t, "head")
			for range head {
				p.ran[p.line], p.either[p.line] = called, inside && !called
				p.line++
			}
			p.block(t, depth-1, called, true)
			p.f.FnMap[id] = istanbulFunc{Decl: span(start, start), Loc: span(start+head-1, p.line)}
			if called {
				p.f.F[id] = 1
			}
			p.either[p.line] = inside
			p.line++
			continue
		}
		p.statement(start, count)
	}
}

func TestRanLinesAreThoseExecutedInsideFunctions(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		p := program{line: 1, ran: map[int]bool{}, either: map[int]bool{}, f: istanbulFile{StatementMap: map[string]istanbulRange{}, FnMap: map[string]istanbulFunc{}, S: map[string]int{}, F: map[string]int{}}}
		p.block(t, 3, true, false)
		var want []int
		for l, ran := range p.ran {
			if ran && !p.either[l] {
				want = append(want, l)
			}
		}
		slices.Sort(want)
		got := slices.DeleteFunc(ranLines(p.f), func(l int) bool { return p.either[l] })
		if !slices.Equal(got, want) {
			t.Fatalf("lines %v, want %v\n%+v", got, want, p.f)
		}
	})
}

// On one line only columns tell the module's statement from the function's.
func TestRanLinesOfAOneLineFunction(t *testing.T) {
	const report = `{"statementMap":{"0":{"start":{"line":1,"column":0},"end":{"line":1,"column":null}},"1":{"start":{"line":1,"column":28},"end":{"line":1,"column":33}}},
		"fnMap":{"0":{"name":"f","decl":{"start":{"line":1,"column":17},"end":{"line":1,"column":18}},"loc":{"start":{"line":1,"column":28},"end":{"line":1,"column":null}}}},
		"s":{"0":1,"1":%d},"f":{"0":%[1]d}}`
	for calls, want := range map[int][]int{0: nil, 2: {1}} {
		var f istanbulFile
		if err := json.Unmarshal(fmt.Appendf(nil, report, calls), &f); err != nil {
			t.Fatal(err)
		}
		if got := ranLines(f); !slices.Equal(got, want) {
			t.Errorf("called %d times: lines %v, want %v", calls, got, want)
		}
	}
}

func TestRoundSeeds(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		campaign := rapid.OneOf(rapid.Just(uint64(0)), rapid.Uint64()).Draw(t, "campaign")
		target := tsTarget{path: rapid.StringMatching(`[a-z]{1,4}/[a-z]{1,4}\.test\.ts`).Draw(t, "path")}
		run := rapid.IntRange(0, 1000).Draw(t, "run")
		seed := roundSeed(campaign, target, run)
		if n, err := strconv.ParseInt(seed, 10, 32); err != nil || n < 0 || strconv.FormatInt(n, 10) != seed {
			t.Fatalf("seed %q; fast-check prints back only a seed in the signed 32-bit range unchanged", seed)
		}
		if again := roundSeed(campaign, target, run); again != seed {
			t.Fatalf("one round has seeds %s and %s", seed, again)
		}
		// Two of these can agree by chance, but not all three.
		if seed == roundSeed(campaign+1, target, run) && seed == roundSeed(campaign, target, run+1) && seed == roundSeed(campaign, tsTarget{path: "x" + target.path}, run) {
			t.Fatalf("seed %s depends on neither the campaign, the round nor the target", seed)
		}
	})
	seen := map[string]string{}
	for campaign := range uint64(10) {
		for run := range 100 {
			for _, path := range []string{"a.test.ts", "b/a.test.ts"} {
				key := fmt.Sprintf("campaign %d, round %d of %s", campaign, run, path)
				seed := roundSeed(campaign, tsTarget{path: path}, run)
				if other, dup := seen[seed]; dup {
					t.Fatalf("%s and %s share seed %s", key, other, seed)
				}
				seen[seed] = key
			}
		}
	}
}

func TestImportsFastCheck(t *testing.T) {
	for src, want := range map[string]bool{
		`import fc from "fast-check";`:                        true,
		`import * as fc from 'fast-check'`:                    true,
		"import {\n  property,\n} from\n  \"fast-check\";":    true,
		`import{test}from"@fast-check/vitest"`:                true,
		`const fc = require("fast-check");`:                   true,
		`const { default: fc } = await import( "fast-check")`: true,
		`export * from "fast-check"`:                          true,
		`import "fast-check"`:                                 true,
		`await import ("fast-check")`:                         true,
		`prerequire("fast-check")`:                            false,
		`import fc from "fast-check-helpers"`:                 false,
		`import fc from "./fast-check"`:                       false,
		`import { test } from "vitest"; // not fast-check`:    false,
		`test("fast-check", () => {})`:                        false,
	} {
		if got := importsFastCheck.MatchString(src); got != want {
			t.Errorf("%q: %v, want %v", src, got, want)
		}
	}
}

const copyRoot = "/tmp/assure-campaign-1/0/tree"

func parsedTarget(path string) tsTarget {
	return tsTarget{u: &campaignUnit{root: copyRoot, unit: copyRoot}, path: path}
}

func asserted(status, title string, messages ...string) vitestAssertion {
	return vitestAssertion{AncestorTitles: []string{"suite"}, Title: title, Status: status, FailureMessages: messages}
}

func finished(code int, files ...vitestFile) vitestRun {
	return vitestRun{ExecResult: adapterkit.ExecResult{Code: code}, report: &vitestReport{TestResults: files}}
}

func TestVerdict(t *testing.T) {
	const property = "Error: Property failed after 1 tests\n{ seed: 4, path: \"0\", endOnFailure: true }\nCounterexample: [1]\nShrunk 0 time(s)"
	a := func(status, message string, tests ...vitestAssertion) vitestFile {
		return vitestFile{Name: copyRoot + "/a.test.ts", Status: status, Message: message, AssertionResults: tests}
	}
	withErrors := func(r vitestRun, errs ...string) vitestRun { r.errors.Unhandled = errs; return r }
	hook := func(r vitestRun, text string) vitestRun { r.errors.Hooks = []string{text}; return r }
	pass, skip := asserted("passed", "ok"), asserted("skipped", "later")
	for name, c := range map[string]struct {
		run        vitestRun
		test, text string // of the failure
		err        string
	}{
		"passes":                      {run: finished(0, a("passed", "", pass, skip))},
		"a test fails":                {run: finished(1, a("failed", "", pass, asserted("failed", "bad", property))), test: "suite > bad", text: "Counterexample: [1]"},
		"a property outside any test": {run: finished(1, a("failed", property)), text: "Counterexample: [1]"},
		"does not load":               {run: finished(1, a("failed", "Cannot find module ./nope")), err: "./nope"},
		"a describe block's hook":     {run: hook(finished(1, a("failed", "", pass)), "Error: no database at "+copyRoot+"/a.ts"), err: "no database at a.ts"},
		"a property in such a hook":   {run: hook(finished(1, a("failed", "", pass)), property), text: "Counterexample: [1]"},
		"skipped in one project only": {run: finished(0, a("passed", "", skip), a("passed", "", pass))},
		"an unhandled error":          {run: withErrors(finished(1, a("passed", "", pass)), "Error: late"), text: "Error: late"},
		"an error the config ignores": {run: withErrors(finished(0, a("passed", "", pass)), "Error: late")},
		"a worker dies":               {run: withErrors(finished(1, a("passed", "", pass, asserted("pending", "busy"))), "Error: worker exited"), test: "suite > busy", text: "worker exited"},
		"a signal ends vitest":        {run: vitestRun{ExecResult: adapterkit.ExecResult{Code: -1, Output: []byte("Aborted")}}, text: "Aborted"},
		"vitest does not start":       {run: vitestRun{ExecResult: adapterkit.ExecResult{Code: 1, Output: []byte("bad config")}}, err: "bad config"},
		"an unexplained exit":         {run: finished(3, a("passed", "", pass)), err: "exited 3"},
		"every test skipped":          {run: finished(0, a("passed", "", skip)), err: errSkipped.Error()},
		"another file ran instead":    {run: finished(0, vitestFile{Name: copyRoot + "/b.test.ts", Status: "passed", AssertionResults: []vitestAssertion{pass}}), err: "did not run it"},
	} {
		t.Run(name, func(t *testing.T) {
			failed, err := parsedTarget("a.test.ts").verdict(c.run)
			switch {
			case c.err != "":
				if err == nil || !strings.Contains(err.Error(), c.err) || failed != nil {
					t.Fatalf("failure %+v, error %v; want an error that mentions %q", failed, err, c.err)
				}
			case err != nil:
				t.Fatal(err)
			case c.text == "":
				if failed != nil {
					t.Fatalf("failure %+v in a run that passed", failed)
				}
			case failed == nil || failed.test != c.test || !strings.Contains(failed.text, c.text):
				t.Fatalf("failure %+v, want test %q with %q", failed, c.test, c.text)
			}
		})
	}
}

// A unit whose config lists projects reports a file once for each project that runs it.
func TestVerdictReadsEveryProjectsResult(t *testing.T) {
	file := func(status string, a vitestAssertion) vitestFile {
		return vitestFile{Name: copyRoot + "/a.test.ts", Status: status, AssertionResults: []vitestAssertion{a}}
	}
	pass, fail := file("passed", asserted("passed", "p")), file("failed", asserted("failed", "p", "Error: only in one project"))
	for name, run := range map[string]vitestRun{"first fails": finished(1, fail, pass), "last fails": finished(1, pass, fail)} {
		if failed, err := parsedTarget("a.test.ts").verdict(run); err != nil || failed == nil || !strings.Contains(failed.text, "only in one project") {
			t.Errorf("%s: failure %+v, error %v; the target failed in one of its projects", name, failed, err)
		}
	}
}

// One failure reads the same whatever the seed, the copy's place and the frames, because the finding's
// ID hashes this text.
func TestCounterexampleIsStable(t *testing.T) {
	word := rapid.StringMatching(`[a-z\[\]"{},:$ ]{1,12}`)
	rapid.Check(t, func(t *rapid.T) {
		test := rapid.SampledFrom([]string{"", "suite > decodes"}).Draw(t, "test")
		value := strings.Join(rapid.SliceOfN(word, 1, 3).Draw(t, "value"), "\n")
		property := rapid.Bool().Draw(t, "property")
		inName := test != "" && rapid.Bool().Draw(t, "seed in name")
		read := func(label string) string {
			seed := rapid.Int32().Draw(t, label+" seed")
			unit := fmt.Sprintf("/tmp/assure-campaign-%d/0/tree/pkg", rapid.Uint32().Draw(t, label+" copy"))
			frame := fmt.Sprintf("\n    at %s/a.ts:%d:1\n    at node:internal:1:1", unit, rapid.IntRange(1, 99).Draw(t, label+" line"))
			f := tsFailure{test: test, text: "Error: " + value + " in " + unit + "/src/a.ts" + frame}
			if property {
				f.text = fmt.Sprintf("Error: Property failed after 3 tests\n{ seed: %d, path: \"2:1\", endOnFailure: true }\nCounterexample: [%s]\nShrunk %d time(s)\nGot Error: x%s",
					seed, value, rapid.IntRange(0, 9).Draw(t, label+" shrunk"), frame)
			}
			if inName {
				f.test += fmt.Sprintf(" (with seed=%d)", seed)
			}
			return tsTarget{u: &campaignUnit{unit: unit}}.counterexample(f)
		}
		a, b := read("one"), read("two")
		if a != b {
			t.Fatalf("one failure reads\n%s\nand\n%s", a, b)
		}
		if !strings.HasPrefix(a, test) || !strings.Contains(a, strings.TrimSpace(value)) {
			t.Fatalf("%q does not hold the test %q and the value %q", a, test, value)
		}
	})
}

func TestCounterexampleIsNeverEmpty(t *testing.T) {
	for _, text := range []string{"", "\n", "    at a (b.ts:1:1)"} {
		if got := parsedTarget("a.test.ts").counterexample(tsFailure{text: text}); got == "" {
			t.Errorf("counterexample of %q is empty; the schema requires one", text)
		}
	}
}

// jsMatcher evaluates patterns as vitest does, with new RegExp(pattern).
func jsMatcher(t *testing.T) func(fataler, string, []string) []bool {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node")
	}
	const program = `require("node:readline").createInterface({ input: process.stdin }).on("line", (l) => {
  const [pattern, names] = JSON.parse(l);
  console.log(JSON.stringify(names.map((n) => new RegExp(pattern).test(n))));
});`
	cmd := exec.Command(node, "-e", program) // ends with its input
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = in.Close()
		if err := cmd.Wait(); err != nil {
			t.Error(err)
		}
	})
	lines := bufio.NewReader(out)
	return func(t fataler, pattern string, names []string) []bool {
		data, err := json.Marshal([]any{pattern, names})
		if err != nil {
			t.Fatalf("%v", err)
		}
		if _, err := in.Write(append(data, '\n')); err != nil {
			t.Fatalf("%v", err)
		}
		line, err := lines.ReadBytes('\n')
		if err != nil {
			t.Fatalf("node rejected the pattern %q: %v", pattern, err)
		}
		var got []bool
		if err := json.Unmarshal(line, &got); err != nil {
			t.Fatalf("%v", err)
		}
		return got
	}
}

func oddName() *rapid.Generator[string] {
	parts := []string{"a", "B", "0", " ", "'", "\"", "$HOME", "$", "^", "`x`", "\\", "\\d", ".", "*", "+", "?", "(", ")", "(x)", "[", "]", "{", "}", "{2}", "|", "/", "-", "--", "=", "&", ";", "#", "!", "~", "%", "<", ">", "é", "😀", "\n", "\t"}
	return rapid.Map(rapid.SliceOfN(rapid.SampledFrom(parts), 1, 6), func(p []string) string { return strings.Join(p, "") })
}

func TestTestPatternMatchesOnlyItsTest(t *testing.T) {
	match := jsMatcher(t)
	rapid.Check(t, func(t *rapid.T) {
		name := oddName().Draw(t, "name")
		others := []string{name + "x", "x" + name, name + name, oddName().Draw(t, "other")}
		got := match(t, testPattern(name), append([]string{name}, others...))
		for i, n := range append([]string{name}, others...) {
			if got[i] != (n == name) {
				t.Fatalf("%q matches %q: %v", testPattern(name), n, got[i])
			}
		}
		// @fast-check/vitest names a test after the seed, which is new in a run without the setup file.
		seeded := func(n string, seed int) string { return fmt.Sprintf("%s (with seed=%d)", n, seed) }
		got = match(t, testPattern(seeded(name, -7)), []string{seeded(name, -7), seeded(name, 12), seeded("x"+name, -7), seeded(name+"x", -7)})
		if !slices.Equal(got, []bool{true, true, false, false}) {
			t.Fatalf("%q matches %v", testPattern(seeded(name, -7)), got)
		}
	})
}

const argumentsScript = `#!/bin/sh
{ pwd; printf '%s\0' "$ASSURE_SEED" "$@"; } >"$ARGUMENTS"
`

// The command is one the user pastes: whatever the names hold, sh must run the unit's vitest in the
// unit with the file and the pattern as they are.
func TestReproduceCommandSurvivesTheShell(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	dirName := rapid.Map(oddName(), func(s string) string { return "n" + strings.NewReplacer("/", "", "\n", "").Replace(s) })
	base := realTempDir(t)
	rapid.Check(t, func(t *rapid.T) {
		dir, err := os.MkdirTemp(base, "case")
		if err != nil {
			t.Fatal(err)
		}
		root := filepath.Join(dir, dirName.Draw(t, "root"))
		unit := root
		for range rapid.IntRange(0, 2).Draw(t, "depth") {
			unit = filepath.Join(unit, dirName.Draw(t, "unit"))
		}
		// npm workspaces install at the top, above the unit.
		modules := rapid.SampledFrom([]string{unit, root}).Draw(t, "modules")
		bin, arguments := filepath.Join(modules, "node_modules", ".bin", "vitest"), filepath.Join(dir, "arguments")
		exe(t, bin, argumentsScript)
		if err := os.MkdirAll(unit, 0o755); err != nil {
			t.Fatal(err)
		}
		file := "tests/" + dirName.Draw(t, "file") + ".test.ts"
		test := rapid.OneOf(rapid.Just(""), oddName()).Draw(t, "test")
		target := tsTarget{path: adapterkit.RelSlash(root, filepath.Join(unit, file)),
			u: &campaignUnit{orig: unit, c: runContext{root: root, tools: map[string]map[string]resolved{unit: {"vitest": {bin: bin}}}}}}
		command := target.command("42", test)
		cmd := exec.Command(sh, "-c", command)
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "ARGUMENTS="+arguments)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", command, err, out)
		}
		data, err := os.ReadFile(arguments)
		if err != nil {
			t.Fatalf("%s did not run the unit's vitest: %v", command, err)
		}
		cwd, rest, _ := strings.Cut(string(data), "\n")
		args := strings.Split(strings.TrimSuffix(rest, "\x00"), "\x00")
		if cwd != unit || args[0] != "42" {
			t.Fatalf("%s\nran in %q with seed %q; want %q and 42", command, cwd, args[0], unit)
		}
		want := []string{"run", "--testTimeout=0", file}
		if test != "" {
			want = append(want, "-t", testPattern(test))
		}
		if !slices.Equal(args[1:], want) {
			t.Fatalf("%s\nran vitest with %q, want %q", command, args[1:], want)
		}
	})
}

func readLink(t *testing.T, p string) string {
	t.Helper()
	link, err := os.Readlink(p)
	if err != nil {
		t.Fatal(err)
	}
	return link
}

func TestModuleLinks(t *testing.T) {
	top, tree := realTempDir(t), realTempDir(t)
	writeTree(t, top, map[string]string{
		"node_modules/vitest/package.json": "{}", "node_modules/@types/node/package.json": "{}", "node_modules/.package-lock.json": "{}",
		"node_modules/.bin/vitest": "", "node_modules/.vite/vitest/results.json": "{}", "node_modules/.vite-temp/x": "", "node_modules/.cache/x": "",
		"packages/a/node_modules/left/package.json": "{}", "packages/a/src/a.ts": "", "packages/b/src/b.ts": "", "packages/away/src/c.ts": "",
	})
	for link, to := range map[string]string{"node_modules/a": "../packages/a", "node_modules/@w/b": "../../packages/b", "node_modules/away": "../packages/away", "node_modules/gone": "../nowhere", "node_modules/self": ".."} {
		p := filepath.Join(top, filepath.FromSlash(link))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(to, p); err != nil {
			t.Fatal(err)
		}
	}
	// The unit does not hold packages/away, so the copy lacks it.
	writeTree(t, tree, map[string]string{"packages/a/src/a.ts": "", "packages/b/src/b.ts": ""})
	before := treeFiles(t, top)
	if err := linkModules(top, tree); err != nil {
		t.Fatal(err)
	}
	at := func(root, rel string) string { return filepath.Join(root, filepath.FromSlash(rel)) }
	for rel, want := range map[string]string{
		"node_modules/vitest": at(top, "node_modules/vitest"), "node_modules/@types/node": at(top, "node_modules/@types/node"),
		"node_modules/.bin": at(top, "node_modules/.bin"), "packages/a/node_modules/left": at(top, "packages/a/node_modules/left"),
		"node_modules/a": at(tree, "packages/a"), "node_modules/@w/b": at(tree, "packages/b"), "node_modules/self": tree,
		"node_modules/away": at(top, "node_modules/away"),
	} {
		if got := readLink(t, at(tree, rel)); got != want {
			t.Errorf("%s links to %s, want %s", rel, got, want)
		}
	}
	for _, rel := range []string{"node_modules/.vite", "node_modules/.vite-temp", "node_modules/.cache"} {
		if _, err := os.Lstat(at(tree, rel)); err == nil {
			t.Errorf("%s is linked, so vitest would write its cache into the installed packages", rel)
		}
	}
	writeTree(t, tree, map[string]string{"node_modules/.vite/results": "x", "packages/a/node_modules/.vite/results": "x"})
	wantSameState(t, "installed packages", before, treeFiles(t, top))
}

// "node_modules/" in .gitignore does not match a symlink, so the copy can start with one.
func TestModuleLinksReplaceACopiedSymlink(t *testing.T) {
	shared, top, tree := realTempDir(t), realTempDir(t), realTempDir(t)
	writeTree(t, shared, map[string]string{"vitest/package.json": "{}"})
	for _, dir := range []string{top, tree} {
		if err := os.Symlink(shared, filepath.Join(dir, "node_modules")); err != nil {
			t.Fatal(err)
		}
	}
	if err := linkModules(top, tree); err != nil {
		t.Fatal(err)
	}
	writeTree(t, tree, map[string]string{"node_modules/.vite/results": "x"})
	if _, err := os.Stat(filepath.Join(shared, ".vite")); err == nil {
		t.Error("a file written into the copy's node_modules is in the installed one")
	}
	if _, err := os.Stat(filepath.Join(tree, "node_modules/vitest/package.json")); err != nil {
		t.Error(err)
	}
}

func TestProcessListings(t *testing.T) {
	name := rapid.SampledFrom([]string{"node", "(sd-pam)", "a b", ") R 1 (", "x) S 7", ""})
	rapid.Check(t, func(t *rapid.T) {
		want := map[int]int{}
		var ps strings.Builder
		for pid := range rapid.IntRange(1, 12).Draw(t, "processes") {
			pid += 2
			parent := rapid.IntRange(1, pid-1).Draw(t, "parent")
			want[pid] = parent
			fmt.Fprintf(&ps, "%*d %*d\n", rapid.IntRange(0, 7).Draw(t, "width"), pid, rapid.IntRange(0, 7).Draw(t, "width"), parent)
			stat := fmt.Sprintf("%d (%s) S %d %d 4 0 -1", pid, name.Draw(t, "name"), parent, pid)
			if gotPid, gotParent, ok := parseStat([]byte(stat)); !ok || gotPid != pid || gotParent != parent {
				t.Fatalf("%q reads as process %d of %d (%v)", stat, gotPid, gotParent, ok)
			}
		}
		if got := parsePS(ps.String()); !maps.Equal(got, want) {
			t.Fatalf("%q reads as %v, want %v", ps.String(), got, want)
		}
		root := rapid.IntRange(1, 13).Draw(t, "root")
		var below []int
		for pid := range want {
			for p := want[pid]; p != 0; p = want[p] {
				if p == root {
					below = append(below, pid)
					break
				}
			}
		}
		got := descendants(want, root)
		slices.Sort(got)
		slices.Sort(below)
		if !slices.Equal(got, below) {
			t.Fatalf("descendants of %d in %v: %v, want %v", root, want, got, below)
		}
	})
}

// A process names itself, with any bytes.
func FuzzParseStat(f *testing.F) {
	for _, name := range []string{"node", "", "a b", ") R 1 (", "x) S 7", "(", "\n", "\xff"} {
		f.Add(name, uint16(12), uint16(1))
	}
	f.Fuzz(func(t *testing.T, name string, pid, parent uint16) {
		stat := fmt.Sprintf("%d (%s) S %d %d 4 0 -1\n", pid, name, parent, pid)
		if gotPid, gotParent, ok := parseStat([]byte(stat)); !ok || gotPid != int(pid) || gotParent != int(parent) {
			t.Fatalf("%q reads as process %d of %d (%v)", stat, gotPid, gotParent, ok)
		}
	})
}

func treeFiles(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(dir, func(p string, e os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.IsDir() && e.Name() == ".git" {
			return filepath.SkipDir
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		detail := ""
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			detail = readLink(t, p)
		case info.Mode().IsRegular():
			detail = strconv.Quote(readFile(t, p))
		}
		_, err = fmt.Fprintf(&b, "%s %s %s\n", info.Mode(), p, detail)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func readFile(t *testing.T, file string) string {
	t.Helper()
	f, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func wantSameState(t *testing.T, what, before, after string) {
	t.Helper()
	if before == after {
		return
	}
	old := strings.Split(before, "\n")
	for _, l := range strings.Split(after, "\n") {
		if !slices.Contains(old, l) {
			t.Errorf("the campaign changed the %s: %s", what, l)
			return
		}
	}
	t.Errorf("the campaign deleted files from the %s", what)
}

// "if (a) return f(⏎x⏎)" gives one range two statements, and only one of them may have run. Go visits a
// map in random order.
func TestRanLinesDoNotDependOnMapOrder(t *testing.T) {
	f := istanbulFile{
		StatementMap: map[string]istanbulRange{"0": span(2, 4), "1": span(2, 4)}, S: map[string]int{"0": 1, "1": 0},
		FnMap: map[string]istanbulFunc{"0": {Decl: span(1, 1), Loc: span(1, 5)}}, F: map[string]int{"0": 1},
	}
	want := ranLines(f)
	for range 100 {
		if got := ranLines(f); !slices.Equal(got, want) {
			t.Fatalf("one report gives lines %v and %v", want, got)
		}
	}
}

// Istanbul leaves out the column where a range runs to the end of its line.
func TestRanLinesOfABodyThatEndsWithItsLine(t *testing.T) {
	column := 1
	call := span(1, 3)
	call.End.Column = &column
	f := istanbulFile{
		StatementMap: map[string]istanbulRange{"0": call}, S: map[string]int{"0": 1},
		FnMap: map[string]istanbulFunc{"0": {Decl: span(1, 1), Loc: span(1, 3)}}, F: map[string]int{"0": 1},
	}
	if got := ranLines(f); !slices.Equal(got, []int{1, 2, 3}) {
		t.Fatalf("lines %v, want 1 to 3", got)
	}
}
