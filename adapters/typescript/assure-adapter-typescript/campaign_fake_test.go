package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fakeTest is what a test file does under the fake vitest. Processes are numbered from 1; without a
// coverage cache, 1 is discovery.
type fakeTest struct {
	Source   string // src/a.ts by default
	Lines    []int  // of Source
	FailIn   []int
	FailFrom int
	BrokenIn []int  // processes in which it fails outside its tests
	Hook     bool   // it is a describe block's hook that fails then
	BrokenAt string // the file its message names, relative to the unit
	NoReport []int  // processes in which vitest exits without a report
	Dies     bool   // ends vitest by a signal
	HangIn   int    // starts a worker that ignores SIGTERM and SIGINT, and waits for it
}

const fakeMark = "// fake: "

func fakeFile(t *testing.T, f fakeTest) string {
	t.Helper()
	data, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	return "import fc from \"fast-check\";\n" + fakeMark + string(data) + "\n"
}

// fakeVitest answers the list and run commands with real vitest's files.
func fakeVitest(args []string) int {
	err := errors.New("usage")
	code := 0
	switch args[0] {
	case "list":
		err = fakeList(flagValue(args, "--json="))
	case "run":
		code, err = fakeRun(args)
	}
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "fake vitest:", err)
		return 70
	}
	return code
}

func flagValue(args []string, prefix string) string {
	for _, a := range args {
		if v, ok := strings.CutPrefix(a, prefix); ok {
			return v
		}
	}
	return ""
}

func writeJSON(file string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return os.WriteFile(file, data, 0o644)
}

func fakeList(out string) error {
	files := []map[string]string{}
	wd, err := os.Getwd()
	if err != nil {
		return err
	}
	err = filepath.WalkDir(wd, func(p string, e fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case e.Name() == "node_modules":
			return filepath.SkipDir
		case strings.HasSuffix(p, ".test.ts"):
			files = append(files, map[string]string{"file": p})
		}
		return nil
	})
	if err != nil {
		return err
	}
	return writeJSON(out, files)
}

func readFake(file string) (f fakeTest, err error) {
	src, err := os.ReadFile(file)
	if err != nil {
		return f, err
	}
	if _, text, ok := strings.Cut(string(src), fakeMark); ok {
		err = json.Unmarshal([]byte(text), &f)
	}
	return f, err
}

func fakeRun(args []string) (int, error) {
	file := args[len(args)-1]
	if declaration := os.Getenv("ASSURE_CAMPAIGN_DECLARATION"); declaration != "" {
		return fakeDriver(args, declaration)
	}
	f, err := readFake(file)
	if err != nil {
		return 0, err
	}
	n, err := recordProcess(filepath.Base(file))
	if err != nil {
		return 0, err
	}
	if err := f.misbehave(n); err != nil {
		return 0, err
	}
	test := vitestAssertion{Title: "holds", Status: "passed", FailureMessages: []string{}}
	result := vitestFile{Name: file, Status: "passed"}
	if slices.Contains(f.FailIn, n) || f.FailFrom > 0 && n >= f.FailFrom {
		result.Status, test.Status = "failed", "failed"
		test.FailureMessages = []string{fmt.Sprintf("Error: Property failed after 1 tests\n{ seed: %s, path: \"0\" }\nCounterexample: [0]\nShrunk 0 time(s)", os.Getenv("ASSURE_SEED"))}
	}
	result.AssertionResults = []vitestAssertion{test}
	if slices.Contains(f.NoReport, n) {
		return 3, nil
	}
	if slices.Contains(f.BrokenIn, n) {
		if result, err = f.broken(file); err != nil {
			return 0, err
		}
	}
	if err := writeJSON(flagValue(args, "--outputFile="), vitestReport{TestResults: []vitestFile{result}}); err != nil {
		return 0, err
	}
	if dir := flagValue(args, "--coverage.reportsDirectory="); dir != "" {
		if err := fakeCoverage(dir, cmp.Or(f.Source, "src/a.ts"), f.Lines); err != nil {
			return 0, err
		}
	}
	if result.Status == "failed" {
		return 1, nil
	}
	return 0, nil
}

func (f fakeTest) broken(file string) (vitestFile, error) {
	wd, err := os.Getwd()
	if err != nil {
		return vitestFile{}, err
	}
	at := filepath.Join(wd, filepath.FromSlash(cmp.Or(f.BrokenAt, "tests/broken.ts")))
	text := "Error: cannot find ./nope imported from " + at
	result := vitestFile{Name: file, Status: "failed", Message: text}
	if f.Hook {
		result.Message = ""
		err = writeJSON(os.Getenv("ASSURE_CAMPAIGN_ERRORS"), campaignErrors{Hooks: []string{text + "\n    at " + at + ":1:1"}, Unhandled: []string{}})
	}
	return result, err
}

func (f fakeTest) misbehave(n int) error {
	// A killed test never deletes its temporary files.
	if _, err := os.MkdirTemp("", "left-*"); err != nil {
		return err
	}
	if f.Dies {
		return dieBySignal()
	}
	if n == f.HangIn {
		return hangInWorker()
	}
	return nil
}

// recordProcess numbers a test file's processes, and keeps the seed of each.
func recordProcess(name string) (int, error) {
	for n := 1; ; n++ {
		f, err := os.OpenFile(filepath.Join(os.Getenv("RECORD"), fmt.Sprintf("%s.%d", name, n)), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return 0, err
		}
		_, err = f.WriteString(os.Getenv("ASSURE_SEED"))
		return n, errors.Join(err, f.Close(), recordOrder(name))
	}
}

// recordOrder keeps the order in which processes started.
func recordOrder(name string) error {
	f, err := os.OpenFile(filepath.Join(os.Getenv("RECORD"), "order"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(f, name)
	return errors.Join(err, f.Close())
}

func fakeCoverage(dir, source string, lines []int) error {
	wd, err := os.Getwd()
	if err != nil {
		return err
	}
	f := istanbulFile{StatementMap: map[string]istanbulRange{}, FnMap: map[string]istanbulFunc{}, S: map[string]int{}, F: map[string]int{}}
	for i, l := range lines {
		id := strconv.Itoa(i)
		f.StatementMap[id], f.FnMap[id] = span(l, l), istanbulFunc{Name: "f", Decl: span(l, l), Loc: span(l, l)}
		f.S[id], f.F[id] = 1, 1
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return writeJSON(filepath.Join(dir, "coverage-final.json"), map[string]istanbulFile{filepath.Join(wd, filepath.FromSlash(source)): f})
}

// fakeScan is a declaration as the fake vitest reads it. Every step is 1, and every base output is 10. Its
// runs are named p/first, p/again and p/<input>/<direction>, where p is a base point.
type fakeScan struct {
	Source    string // src/a.ts by default
	Lines     []int  // of Source
	Points    []string
	Inputs    []string
	Malformed string
	Errors    map[string]string // by run; @ stands for the copy of the unit
	Dies      string            // the run that ends vitest by a signal
	Hangs     string            // the run that starts a worker which ignores signals, and waits for it
	Exits     bool              // vitest ends before it runs anything
	Prints    string            // what vitest prints first; @ stands for the copy of the unit
	LoadsIn   string            // the name of the only directory whose config can load it; any by default
}

const scanMark = "// fake scan: "

func scanFile(t *testing.T, f fakeScan) string {
	t.Helper()
	data, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	return "export {};\n" + scanMark + string(data) + "\n"
}

// fakeDriver writes what the real driver does for the declaration, without running the driver's code.
func fakeDriver(args []string, declaration string) (int, error) {
	if _, err := os.Stat(args[len(args)-1]); err != nil {
		return 0, err
	}
	src, err := os.ReadFile(declaration)
	if err != nil {
		return 0, err
	}
	var f fakeScan
	_, text, _ := strings.Cut(string(src), scanMark)
	if err := json.Unmarshal([]byte(text), &f); err != nil {
		return 0, err
	}
	if _, err := recordProcess(filepath.Base(declaration)); err != nil {
		return 0, err
	}
	wd, err := os.Getwd()
	if err != nil {
		return 0, err
	}
	if _, err := fmt.Print(strings.ReplaceAll(f.Prints, "@", wd)); err != nil {
		return 0, err
	}
	if f.Exits {
		return 3, nil
	}
	if loads := f.LoadsIn == "" || f.LoadsIn == filepath.Base(wd); !loads {
		f.Lines = nil
		err = os.WriteFile(os.Getenv("ASSURE_SCAN_FILE"), []byte("{\"error\": \"it does not load: no alias @table\"}\n"), 0o644)
	} else {
		err = f.scan()
	}
	if err != nil {
		return 0, err
	}
	if dir := flagValue(args, "--coverage.reportsDirectory="); dir != "" {
		return 0, fakeCoverage(dir, cmp.Or(f.Source, "src/a.ts"), f.Lines)
	}
	return 0, nil
}

func (f fakeScan) scan() error {
	out, err := os.OpenFile(os.Getenv("ASSURE_SCAN_FILE"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(out)
	if f.Malformed != "" {
		return errors.Join(enc.Encode(map[string]string{"malformed": f.Malformed}), out.Close())
	}
	points, steps := []map[string]any{}, []map[string]string{}
	for _, p := range f.Points {
		points = append(points, map[string]any{"name": p, "inputs": f.Inputs})
	}
	for _, in := range f.Inputs {
		steps = append(steps, map[string]string{"input": in, "step": "1"})
	}
	if err := enc.Encode(map[string]any{"points": points, "steps": steps}); err != nil {
		return err
	}
	for _, p := range f.Points {
		if err := f.run(enc, p+"/first", "10"); err != nil {
			return err
		}
		if os.Getenv("ASSURE_SCAN_BASE_ONLY") != "" {
			continue
		}
		for _, in := range f.Inputs {
			if err := errors.Join(f.run(enc, p+"/"+in+"/up", "11"), f.run(enc, p+"/"+in+"/down", "9")); err != nil {
				return err
			}
		}
		if err := f.run(enc, p+"/again", "10"); err != nil {
			return err
		}
	}
	return out.Close()
}

func (f fakeScan) run(enc *json.Encoder, name, value string) error {
	switch name {
	case f.Dies:
		return dieBySignal()
	case f.Hangs:
		return hangInWorker()
	}
	text, ok := f.Errors[name]
	if !ok {
		return enc.Encode(map[string]any{"outputs": map[string]string{"fee": value}})
	}
	wd, err := os.Getwd()
	if err != nil {
		return err
	}
	return enc.Encode(map[string]string{"error": strings.ReplaceAll(text, "@", wd)})
}

// fakeWorker is one that does not notice signals or the end of vitest, and ends by itself long after
// the test.
func fakeWorker() {
	signal.Ignore(os.Interrupt, syscall.SIGTERM)
	file := filepath.Join(os.Getenv("RECORD"), "worker.pid")
	if err := os.WriteFile(file, []byte(strconv.Itoa(os.Getpid())), 0o644); err != nil {
		panic(err)
	}
	time.Sleep(time.Minute)
	os.Exit(0)
}

func hangInWorker() error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(self)
	cmd.Env = append(os.Environ(), asWorker+"=1")
	return cmd.Run()
}

func dieBySignal() error {
	self, err := os.FindProcess(os.Getpid())
	if err != nil {
		return err
	}
	if err := self.Kill(); err != nil {
		return err
	}
	select {}
}

// checkGone wants the processes whose IDs the file holds to have ended.
func checkGone(t *testing.T, file string) {
	t.Helper()
	pids := strings.Fields(readFile(t, file))
	if len(pids) == 0 {
		t.Fatalf("%s names no process", file)
	}
	for _, s := range pids {
		pid, err := strconv.Atoi(s)
		if err != nil {
			t.Fatal(err)
		}
		if !ended(pid) {
			t.Errorf("vitest worker %d is still running", pid)
			if p, err := os.FindProcess(pid); err == nil {
				_ = p.Kill()
			}
		}
	}
}
