//go:build unix

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// These tests are not parallel: a fork while a script is being written makes its exec fail with ETXTBSY.

// stubGo stands for the real go. STUB_DO runs once the call has been recorded.
const stubGo = `#!/bin/sh
printf '%s\0' "$@" > "$STUB_RECORD/argv"
printf '%s\n' "$TMPDIR" "$TMP" "$TEMP" "$GOTMPDIR" > "$STUB_RECORD/env"
eval "$STUB_DO"
`

const wrappedModule = "example.com/m"

type wrapper struct {
	path, record string
	env          []string
	mutants      string
	cleanup      func()
}

func newWrapper(t *testing.T) wrapper {
	t.Helper()
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"go.mod": "module " + wrappedModule + "\n\ngo 1.26\n"})
	env, cleanup, err := goWrapperEnv(dir)
	if err != nil {
		t.Fatal(err)
	}
	stub := filepath.Join(t.TempDir(), "stub")
	if err := os.WriteFile(stub, []byte(stubGo), 0o755); err != nil {
		t.Fatal(err)
	}
	w := wrapper{record: t.TempDir(), cleanup: cleanup}
	w.env = append(append(os.Environ(), env...), "ASSURE_REAL_GO="+stub, "STUB_RECORD="+w.record)
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "ASSURE_MUTANT_TMP="); ok {
			w.mutants = v
		}
		if v, ok := strings.CutPrefix(kv, "PATH="); ok {
			w.path = filepath.Join(filepath.SplitList(v)[0], "go")
		}
	}
	return w
}

func (w wrapper) command(do string, args ...string) *exec.Cmd {
	cmd := exec.Command(w.path, args...)
	cmd.Env = append(slices.Clone(w.env), "STUB_DO="+do)
	return cmd
}

// run returns the wrapper's process id with its result.
func (w wrapper) run(t interface{ Fatal(...any) }, do string, args ...string) (pid, code int, out string) {
	cmd := w.command(do, args...)
	b, err := cmd.CombinedOutput()
	if _, exited := errors.AsType[*exec.ExitError](err); err != nil && !exited {
		t.Fatal(err)
	}
	return cmd.ProcessState.Pid(), cmd.ProcessState.ExitCode(), string(b)
}

func (w wrapper) recorded(t interface{ Fatal(...any) }, name, sep string) []string {
	b, err := os.ReadFile(filepath.Join(w.record, name))
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(string(b), sep)
	return parts[:len(parts)-1]
}

func waitUntil(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); !done(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("after 30 seconds, still not true: %s", what)
		}
	}
}

func isGone(path string) bool {
	_, err := os.Lstat(path)
	return errors.Is(err, os.ErrNotExist)
}

func wantFromGoTest(args, lines []string, code int) ([]string, int) {
	want := slices.Clone(args)
	for i, a := range want {
		if a == wrappedModule {
			want[i] = "."
		}
	}
	if code == 1 && slices.ContainsFunc(lines, func(l string) bool {
		return strings.HasPrefix(l, "FAIL\t") && (strings.HasSuffix(l, "[build failed]") || strings.HasSuffix(l, "[setup failed]"))
	}) {
		return want, 2
	}
	return want, code
}

func equalButForCount(got, want []string) bool {
	for i, a := range got {
		if a == "-count=1" && slices.Equal(slices.Delete(slices.Clone(got), i, i+1), want) {
			return true
		}
	}
	return false
}

func TestGoWrapperPassesArgumentsOutputAndExitCodeThrough(t *testing.T) {
	w := newWrapper(t)
	t.Cleanup(w.cleanup)
	arg := rapid.OneOf(
		rapid.SampledFrom([]string{wrappedModule, wrappedModule + "/a", ".", "-count=3", "-run=^$", "", "a b", "*", "$HOME", "it's", `"`, `\`, "a\nb\n", "--", "-n", "test"}),
		rapid.StringOf(rapid.Rune().Filter(func(r rune) bool { return r != 0 })),
	)
	line := rapid.SampledFrom([]string{"ok  \tx\t0.1s", "FAIL", "FAIL\tx [build failed]", "FAIL\tx [setup failed]", "    FAIL\tx [build failed]", "FAIL\tx\t0.1s"})
	rapid.Check(t, func(rt *rapid.T) {
		args := rapid.SliceOfN(arg, 0, 6).Draw(rt, "args")
		isTest := rapid.Bool().Draw(rt, "is test")
		if isTest {
			args = append([]string{"test"}, args...)
		} else {
			args = append([]string{rapid.SampledFrom([]string{"build", "list", "vet", "testx", ""}).Draw(rt, "command")}, args...)
		}
		lines := rapid.SliceOfN(line, 0, 3).Draw(rt, "lines")
		code := rapid.OneOf(rapid.Just(1), rapid.IntRange(0, 255)).Draw(rt, "code")

		output := ""
		for _, l := range lines {
			output += l + "\n"
		}
		do := "printf %s '" + output + "'; echo to-stderr >&2; exit " + strconv.Itoa(code)
		_, gotCode, gotOut := w.run(rt, do, args...)

		want, wantCode := args, code
		if isTest {
			want, wantCode = wantFromGoTest(args, lines, code)
		}
		got := w.recorded(rt, "argv", "\x00")
		same := slices.Equal(got, want) || isTest && equalButForCount(got, want)
		if !same {
			rt.Fatalf("go got %q for %q; want the same, but for -count=1 and the module path as . in go test", got, args)
		}
		if gotCode != wantCode || gotOut != output+"to-stderr\n" {
			rt.Fatalf("exit code %d and output %q; want %d and %q", gotCode, gotOut, wantCode, output+"to-stderr\n")
		}
	})
}

func TestGoWrapperKeepsTheMeaningOfGoTestFlags(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"go.mod": "module " + wrappedModule + "\n\ngo 1.26\n",
		"a/a_test.go": "package a\n\nimport (\n\t\"flag\"\n\t\"fmt\"\n\t\"testing\"\n)\n\n" +
			"func TestF(t *testing.T) { fmt.Printf(\"ran with %q\\n\", flag.Args()) }\n",
	})
	for name, c := range map[string]struct {
		args []string
		line string
		runs int
	}{
		"-C must stay first":              {[]string{"-C", "a", "-v", "."}, `ran with []`, 1},
		"-count is the caller's":          {[]string{"-count=2", "-v", "./a"}, `ran with []`, 2},
		"-args takes everything after it": {[]string{"-v", "./a", "-args", "x"}, `ran with ["x"]`, 1},
	} {
		t.Run(name, func(t *testing.T) {
			code, out := wrappedGo(t, dir, append([]string{"test"}, c.args...)...)
			if n := strings.Count(out, c.line+"\n"); code != 0 || n != c.runs {
				t.Errorf("wrapped `go test %s` exited %d and printed %q %d times; want exit 0 and %d\n%s", strings.Join(c.args, " "), code, c.line, n, c.runs, out)
			}
		})
	}
}

func TestWrappedTestRunsWithoutATestLogInItsOwnDirectory(t *testing.T) {
	dir := t.TempDir()
	record := filepath.Join(t.TempDir(), "record")
	t.Setenv("RECORD", record)
	writeFiles(t, dir, map[string]string{
		"go.mod": "module " + wrappedModule + "\n\ngo 1.26\n",
		"a/a_test.go": "package a\n\nimport (\n\t\"os\"\n\t\"strings\"\n\t\"testing\"\n)\n\nfunc TestF(t *testing.T) {\n" +
			"\tif err := os.WriteFile(os.Getenv(\"RECORD\"), []byte(os.TempDir()+\"\\n\"+strings.Join(os.Args, \"\\n\")), 0o644); err != nil {\n\t\tt.Fatal(err)\n\t}\n}\n",
	})
	if code, out := wrappedGo(t, dir, "test", "-timeout", "60s", "-failfast", "./a"); code != 0 {
		t.Fatalf("exited %d\n%s", code, out)
	}
	b, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(string(b), "\n")
	if !strings.Contains(got[0], string(filepath.Separator)+"asw-") {
		t.Errorf("the test's temporary directory is %s; want the wrapper's", got[0])
	}
	if slices.ContainsFunc(got[1:], func(a string) bool { return strings.Contains(a, "testlogfile") }) {
		t.Errorf("the test binary got %q; want no -test.testlogfile", got[1:])
	}
}

func TestAMutantsDirectoryLivesExactlyAsLongAsItsWrapper(t *testing.T) {
	w := newWrapper(t)
	t.Cleanup(w.cleanup)
	mutants := t.TempDir()
	w.env = append(w.env, "ASSURE_MUTANT_TMP="+mutants)

	held := w.command(`echo > "$TMPDIR/f"; echo > "$STUB_RECORD/ready"; exec sleep 60`, "test")
	held.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := held.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { killGroup(t, held.Process.Pid) })
	reap := func() {
		_ = held.Process.Kill()
		_ = held.Wait()
	}
	t.Cleanup(reap)
	waitUntil(t, "the wrapped go started", func() bool { return !isGone(filepath.Join(w.record, "ready")) })
	own := filepath.Join(mutants, strconv.Itoa(held.Process.Pid))
	env := w.recorded(t, "env", "\n")
	if !slices.Equal(env, slices.Repeat(env[:1], 4)) || !strings.HasPrefix(env[0], own+"/") {
		t.Fatalf("TMPDIR, TMP, TEMP and GOTMPDIR are %q; want one directory in %s", env, own)
	}

	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		clearMutants(mutants, 5*time.Millisecond, stop)
		close(stopped)
	}()
	t.Cleanup(func() {
		close(stop)
		<-stopped
	})
	// Each deletion shows that another pass has looked at the live wrapper's directory too.
	for range 3 {
		pid, _, _ := w.run(t, `echo > "$TMPDIR/f"`, "test")
		waitUntil(t, "the directory of a wrapper that exited is deleted", func() bool { return isGone(filepath.Join(mutants, strconv.Itoa(pid))) })
	}
	if isGone(filepath.Join(env[0], "f")) {
		t.Fatal("the directory of a live wrapper was deleted")
	}
	reap()
	waitUntil(t, "the directory of a wrapper that SIGKILL ended is deleted", func() bool { return isGone(own) })
}

func TestGoWrapperEnvClearsMutantsWhileItRuns(t *testing.T) {
	w := newWrapper(t)
	t.Cleanup(w.cleanup)
	pid, code, out := w.run(t, `test -d "$TMPDIR"`, "test")
	if code != 0 {
		t.Fatalf("the wrapped go had no temporary directory\n%s", out)
	}
	waitUntil(t, "the mutant's directory is deleted before cleanup", func() bool { return isGone(filepath.Join(w.mutants, strconv.Itoa(pid))) })
}

func TestGoWrapperCleanupDeletesEverything(t *testing.T) {
	for name, do := range map[string]string{
		"files":            `mkdir "$TMPDIR/d"; echo > "$TMPDIR/d/f"`,
		"a read-only tree": `mkdir "$TMPDIR/d"; echo > "$TMPDIR/d/f"; chmod 500 "$TMPDIR/d"`,
	} {
		t.Run(name, func(t *testing.T) {
			tmp := t.TempDir()
			t.Setenv("TMPDIR", tmp)
			w := newWrapper(t)
			w.run(t, do, "test")
			w.cleanup()
			left, err := os.ReadDir(tmp)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range left {
				t.Errorf("cleanup left %s", e.Name())
			}
			// Lets t.TempDir delete what cleanup did not.
			_ = filepath.WalkDir(tmp, func(p string, e os.DirEntry, err error) error {
				if err == nil && e.IsDir() {
					_ = os.Chmod(p, 0o700)
				}
				return nil
			})
		})
	}
}
