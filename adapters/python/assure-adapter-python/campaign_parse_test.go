package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/hello-world-bfree/assure/internal/adapterkit"
)

func logText() *rapid.Generator[string] {
	return rapid.Map(rapid.SliceOfN(rapid.SampledFrom([]string{"a", "é", "\n", "\"", "\\", "{", "}", "\u2028", " ", "|", "[x]"}), 0, 6), func(p []string) string { return strings.Join(p, "") })
}

// A round can be killed at any byte. Every event whose line is complete counts, in order.
func TestCampaignLogCutAnywhere(t *testing.T) {
	file := filepath.Join(t.TempDir(), "log.jsonl")
	rapid.Check(t, func(t *rapid.T) {
		var data []byte
		var events []campaignEvent
		var ends []int
		for range rapid.IntRange(0, 6).Draw(t, "events") {
			e := campaignEvent{Event: rapid.SampledFrom([]string{"collected", "broken", "result", "later"}).Draw(t, "event"),
				ID: logText().Draw(t, "id"), Name: logText().Draw(t, "name"), Text: logText().Draw(t, "text"), Outcome: "failed"}
			line, err := json.Marshal(e)
			if err != nil {
				t.Fatal(err)
			}
			data = append(append(data, line...), '\n')
			events, ends = append(events, e), append(ends, len(data))
		}
		cut := rapid.IntRange(0, len(data)).Draw(t, "cut")
		var want campaignLog
		for i, e := range events {
			switch {
			case ends[i] > cut:
			case e.Event == "collected":
				want.collected = append(want.collected, e)
			case e.Event == "broken":
				want.broken = append(want.broken, e)
			case e.Event == "result":
				want.results = append(want.results, e)
			}
		}
		if err := os.WriteFile(file, data[:cut], 0o644); err != nil {
			t.Fatal(err)
		}
		got, err := readCampaignLog(file)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("read %+v (%v)\nwant %+v", got, err, want)
		}
	})
}

func TestCampaignLogOfARunThatWroteNone(t *testing.T) {
	if got, err := readCampaignLog(filepath.Join(t.TempDir(), "absent")); err != nil || !reflect.DeepEqual(got, campaignLog{}) {
		t.Fatalf("read %+v, %v; a run killed before its first event has none", got, err)
	}
}

func TestCampaignLogRejectsACompleteLineThatIsNotAnEvent(t *testing.T) {
	file := filepath.Join(t.TempDir(), "log.jsonl")
	if err := os.WriteFile(file, []byte("{\"event\":\"collected\"}\n{\"event\":\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := readCampaignLog(file); err == nil {
		t.Fatalf("read %+v; an unreadable line can hide a failure", got)
	}
}

// statistics formats what Hypothesis's describe_statistics prints: "old" as in 6.156, else as in 6.165.
func statistics(old bool, phases [][3]int) string {
	var b strings.Builder
	b.WriteString("tests/test_a.py::test_a:\n\n")
	for i, name := range []string{"reuse", "generate", "shrink"} {
		if phases[i] == ([3]int{}) {
			continue
		}
		format := "    - %d passing, %d failing, and %d invalid test cases\n"
		if old {
			format = "    - %d passing examples, %d failing examples, %d invalid examples\n"
		}
		fmt.Fprintf(&b, "  - during %s phase (0.12 seconds):\n    - Typical runtimes: ~ 0-1 ms, of which < 1ms in data generation\n", name)
		fmt.Fprintf(&b, format, phases[i][0], phases[i][1], phases[i][2])
		if name == "generate" {
			b.WriteString("    - Found 1 distinct error in this phase\n    - Events:\n      * 50.00%, 3 passing, 4 failing\n")
		}
		b.WriteString("\n")
	}
	b.WriteString("  - Stopped because settings.max_examples=100")
	return b.String()
}

func TestInputsSumsTheGeneratedExamples(t *testing.T) {
	count := rapid.OneOf(rapid.Just(0), rapid.IntRange(0, 9), rapid.IntRange(0, 60_000))
	phase := rapid.Custom(func(t *rapid.T) [3]int {
		return [3]int{count.Draw(t, "passing"), count.Draw(t, "failing"), count.Draw(t, "invalid")}
	})
	rapid.Check(t, func(t *rapid.T) {
		old := rapid.Bool().Draw(t, "old wording")
		var log campaignLog
		var want int64
		reported := false
		for range rapid.IntRange(0, 4).Draw(t, "results") {
			phases := rapid.SliceOfN(phase, 3, 3).Draw(t, "phases")
			r := campaignEvent{Event: "result", Statistics: statistics(old, phases)}
			if rapid.IntRange(0, 4).Draw(t, "without") == 0 {
				r.Statistics = ""
			} else if phases[0] != ([3]int{}) || phases[1] != ([3]int{}) {
				reported = true
				want += int64(phases[0][0] + phases[0][1] + phases[1][0] + phases[1][1])
			}
			log.results = append(log.results, r)
		}
		if got, ok := log.inputs(); got != want || ok != reported {
			t.Fatalf("inputs %d, %v; want %d, %v\n%+v", got, ok, want, reported, log.results)
		}
	})
}

// The counterexample is what pytest marks with E, whatever source lines are printed around it, and
// does not depend on where the test object was in memory.
func TestCounterexampleKeepsTheMarkedLines(t *testing.T) {
	word := rapid.StringMatching(`[a-z(=,]{1,8}`)
	rapid.Check(t, func(t *rapid.T) {
		var one, two, want []string
		address := rapid.Uint64Range(1, 1<<48)
		marked := false
		for range rapid.IntRange(1, 8).Draw(t, "lines") {
			w := word.Draw(t, "word")
			switch rapid.SampledFrom([]string{"source", "marked", "object", "empty", "Error"}).Draw(t, "kind") {
			case "source":
				one, two = append(one, ">   "+w), append(two, ">   "+w)
			case "Error":
				one, two = append(one, "Error "+w), append(two, "Error "+w)
			case "marked":
				one, two, want, marked = append(one, "E   "+w), append(two, "E   "+w), append(want, w), true
			case "empty":
				one, two, want = append(one, "E"), append(two, "E"), append(want, "")
			case "object":
				line := "E       self=<test_a.TestA object at 0x%x>,"
				one = append(one, fmt.Sprintf(line, address.Draw(t, "one")))
				two = append(two, fmt.Sprintf(line, address.Draw(t, "two")))
				want, marked = append(want, "    self=<test_a.TestA object>,"), true
			}
		}
		a, b := counterexample(strings.Join(one, "\n")), counterexample(strings.Join(two, "\n"))
		if a != b {
			t.Fatalf("one failure at two addresses reads\n%s\nand\n%s", a, b)
		}
		expect := strings.TrimSpace(strings.Join(want, "\n"))
		if !marked {
			expect = strings.TrimSpace(strings.Join(one, "\n"))
		}
		if a != expect {
			t.Fatalf("from\n%s\ngot\n%s\nwant\n%s", strings.Join(one, "\n"), a, expect)
		}
	})
}

func TestCounterexampleIsNeverEmpty(t *testing.T) {
	for _, text := range []string{"", "\n", "E", "E   \nE"} {
		if counterexample(text) == "" {
			t.Errorf("counterexample(%q) is empty; the schema requires one", text)
		}
	}
}

const argumentsScript = `#!/bin/sh
{ pwd; printf '%s\0' "$HYPOTHESIS_STORAGE_DIRECTORY" "$@"; } >"$ARGUMENTS"
`

// The command is one the user pastes: whatever the names hold, sh must run the unit's Python in the
// unit with the test and the saved examples as they are.
func TestReproduceCommandSurvivesTheShell(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	name := rapid.Map(rapid.SliceOfN(rapid.SampledFrom([]string{"a", "'", "\"", " ", "$HOME", "`x`", "\\", "*", ";", "&", "é", "(", "~", "#", "!"}), 1, 4),
		func(p []string) string { return "n" + strings.Join(p, "") })
	base := realTempDir(t)
	rapid.Check(t, func(t *rapid.T) {
		dir, err := os.MkdirTemp(base, "case")
		if err != nil {
			t.Fatal(err)
		}
		root := filepath.Join(dir, name.Draw(t, "root"))
		unit := root
		for range rapid.IntRange(0, 2).Draw(t, "depth") {
			unit = filepath.Join(unit, name.Draw(t, "unit"))
		}
		venv := filepath.Join(dir, name.Draw(t, "venv"))
		python, arguments := filepath.Join(venv, "python"), filepath.Join(dir, "arguments")
		writeTree(t, venv, map[string]string{"python": argumentsScript})
		if err := os.Chmod(python, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(unit, 0o755); err != nil {
			t.Fatal(err)
		}
		file := "tests/test_" + name.Draw(t, "file") + ".py"
		test := "test_x[" + rapid.OneOf(name, rapid.Just("a\nb")).Draw(t, "parameter") + "]"
		storage := ""
		if rapid.Bool().Draw(t, "saved") {
			storage = filepath.Join(dir, name.Draw(t, "storage"))
		}
		target := pyTarget{name: "test_x", path: adapterkit.RelSlash(root, filepath.Join(unit, file)),
			u: &campaignUnit{orig: unit, c: runContext{root: root, units: map[string]unitEnv{unit: {python: python}}}}}
		command := target.command(storage, test)
		cmd := exec.Command(sh, "-c", command)
		cmd.Dir = root
		cmd.Env = append(cleanEnv(), "ARGUMENTS="+arguments)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", command, err, out)
		}
		data, err := os.ReadFile(arguments)
		if err != nil {
			t.Fatalf("%s did not run the virtualenv's Python: %v", command, err)
		}
		cwd, rest, _ := strings.Cut(string(data), "\n")
		args := strings.Split(strings.TrimSuffix(rest, "\x00"), "\x00")
		if cwd != unit || args[0] != storage {
			t.Fatalf("%s\nran in %q with storage %q; want %q and %q", command, cwd, args[0], unit, storage)
		}
		if !slices.Equal(args[1:3], []string{"-m", "pytest"}) || args[len(args)-1] != file+"::"+test {
			t.Fatalf("%s\nran Python with %q; want pytest on %q", command, args[1:], file+"::"+test)
		}
	})
}

func TestSavedExamplesRoundTrip(t *testing.T) {
	base := t.TempDir()
	rapid.Check(t, func(t *rapid.T) {
		dir, err := os.MkdirTemp(base, "case")
		if err != nil {
			t.Fatal(err)
		}
		want := map[string][]byte{}
		for range rapid.IntRange(0, 4).Draw(t, "examples") {
			p := "examples/" + rapid.StringMatching(`[0-9a-f]{2}/[0-9a-f]{2}`).Draw(t, "path")
			want[p] = rapid.SliceOfN(rapid.Byte(), 0, 5).Draw(t, "data")
		}
		if err := writeExamples(dir, want); err != nil {
			t.Fatal(err)
		}
		// Hypothesis also keeps tables here that hold no example.
		writeTree(t, dir, map[string]string{"unicode_data/15.0/charmap.json.gz": "x"})
		got, err := savedExamples(dir)
		if err != nil || len(got) != len(want) {
			t.Fatalf("read %v (%v), want %v", got, err, want)
		}
		for p, data := range want {
			if string(got[p]) != string(data) {
				t.Fatalf("%s holds %q, want %q", p, got[p], data)
			}
		}
	})
	if got, err := savedExamples(filepath.Join(base, "absent")); err != nil || len(got) > 0 {
		t.Fatalf("read %v, %v from a storage directory Hypothesis never created", got, err)
	}
}
