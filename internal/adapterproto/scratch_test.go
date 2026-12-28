//go:build unix

package adapterproto

import (
	"bytes"
	"encoding/json"
	"errors"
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

// scratchPrelude starts a child that only SIGKILL ends, and leaves a tree that os.RemoveAll cannot delete.
const scratchPrelude = groupPrelude + stubborn + `printf '%s\n' "$TMPDIR" "$TMP" "$TEMP" "$GOTMPDIR" > env
mkdir -p "$TMPDIR/mod/a" && echo x > "$TMPDIR/mod/a/f" && chmod 500 "$TMPDIR/mod/a" "$TMPDIR/mod"
`

// adapterDir returns a work tree for which `/bin/sh run` runs script. The script is never executed as a
// file, because a parallel fork can hold it open for writing, and exec then fails with ETXTBSY.
func adapterDir(t *testing.T, script string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "run"), []byte(script+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func runScratch(root, dir string, limit int64, timeout time.Duration) (string, error) {
	raw, err := invokeScratch(root, limit, 10*time.Millisecond, "/bin/sh", dir, "sh", timeout)
	return string(raw), err
}

func requireEmpty(t *testing.T, root string) {
	t.Helper()
	left, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range left {
		t.Errorf("%s is left in the root", e.Name())
	}
}

func recordedEnv(t *testing.T, dir string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "env"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

func TestRunGivesTheAdapterItsOwnTemporaryDirectory(t *testing.T) {
	for _, k := range []string{"TMPDIR", "TMP", "TEMP", "GOTMPDIR"} {
		t.Setenv(k, t.TempDir())
	}
	t.Setenv("ASSURE_TEST_INHERITED", "yes")
	root := t.TempDir()
	dir := adapterDir(t, scratchPrelude+`printf %s "$ASSURE_TEST_INHERITED"`)
	var last string
	for range 2 {
		out, err := runScratch(root, dir, 1<<30, time.Minute)
		if err != nil || out != "yes" {
			t.Fatalf("got %q, %v; want the rest of the environment unchanged", out, err)
		}
		env := recordedEnv(t, dir)
		if !slices.Equal(env, slices.Repeat(env[:1], 4)) || filepath.Dir(env[0]) != root || env[0] == last {
			t.Fatalf("TMPDIR, TMP, TEMP and GOTMPDIR are %q; want one new directory in %s", env, root)
		}
		last = env[0]
		requireEmpty(t, root)
		requireGroupGone(t, dir)
	}
}

func TestRunObjectiveUsesAndDeletesADirectoryInTheRoot(t *testing.T) {
	root := t.TempDir()
	t.Setenv("ASSURE_TMPDIR", root)
	fakeAdapter(t, "go", scratchPrelude+`echo '{"protocol":2,"evidence":[],"tool_versions":{"go":"go1.27.5"},"pinned_by":{}}'`)
	dir := t.TempDir()
	if _, err := RunObjective(dir, "go", "VER-X", "HEAD", "out", time.Minute); err != nil {
		t.Fatal(err)
	}
	tmp := recordedEnv(t, dir)[0]
	if !strings.HasPrefix(tmp, root+"/") {
		t.Errorf("the adapter's directory is %s; want one in the root", tmp)
	}
	if _, err := os.Lstat(tmp); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%s is left after the run: %v", tmp, err)
	}
	requireGroupGone(t, dir)
}

func TestRunDeletesTheDirectoryAndEndsTheGroupHoweverTheAdapterEnds(t *testing.T) {
	const limit = 1 << 20
	const pastLimit = `head -c 1048577 /dev/zero > "$TMPDIR/big"; `
	for name, c := range map[string]struct{ script, out, err string }{
		"success":                        {script: "echo response", out: "response\n"},
		"failure":                        {script: "echo adapter-broke >&2; exit 3", err: "adapter-broke"},
		"over the limit":                 {script: pastLimit + "wait", err: "limit of 1 MiB"},
		"over the limit, exits 0":        {script: "trap 'echo response; exit 0' TERM; " + pastLimit + "wait", err: "limit of 1 MiB"},
		"at the limit for several polls": {script: `head -c 1048574 /dev/zero > "$TMPDIR/big"; sleep 0.3; echo response`, out: "response\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root, dir := t.TempDir(), adapterDir(t, scratchPrelude+c.script)
			// A run also deletes what an earlier assure left when it was killed.
			if err := os.MkdirAll(filepath.Join(root, "asr-abandoned", "d"), 0o755); err != nil {
				t.Fatal(err)
			}
			out, err := runScratch(root, dir, limit, time.Minute)
			if c.err == "" && (err != nil || out != c.out) {
				t.Errorf("got %q, %v; want %q", out, err, c.out)
			}
			var ae *Error
			if c.err != "" && (!errors.As(err, &ae) || ae.Sub != "run" || !strings.Contains(err.Error(), c.err)) {
				t.Errorf("got error %v; want one from run that mentions %q", err, c.err)
			}
			requireEmpty(t, root)
			requireGroupGone(t, dir)
		})
	}
}

func TestRunDeletesTheDirectoryAndEndsTheGroupAfterATimeout(t *testing.T) {
	t.Parallel()
	root, dir := t.TempDir(), adapterDir(t, scratchPrelude+"echo > started; wait")
	// A slow machine may need longer than the first timeout to start the adapter's child.
	for timeout := 500 * time.Millisecond; ; timeout *= 4 {
		_, err := runScratch(root, dir, 1<<30, timeout)
		if want := "timeout of " + timeout.String(); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("got error %v; want one that mentions %q", err, want)
		}
		requireEmpty(t, root)
		if _, err := os.Stat(filepath.Join(dir, "started")); err == nil {
			break
		}
		if timeout > 30*time.Second {
			t.Fatalf("the adapter did not start its child within %s", timeout)
		}
	}
	requireGroupGone(t, dir)
}

func TestRunWithoutARootNamesTheAdapter(t *testing.T) {
	_, err := runScratch(filepath.Join(t.TempDir(), "absent"), adapterDir(t, "echo response"), 1<<30, time.Minute)
	var ae *Error
	if !errors.As(err, &ae) || ae.Adapter != "sh" || ae.Sub != "run" {
		t.Fatalf("got %v; want an *Error that names the adapter", err)
	}
}

// startHelper starts an assure process. ignored is a signal that is ignored when it starts, as nohup
// does with HUP, or "".
func startHelper(t *testing.T, h helper, ignored string) (cmd *exec.Cmd, output *bytes.Buffer) {
	t.Helper()
	task, err := json.Marshal(h)
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd = exec.Command(exe)
	if ignored != "" {
		cmd = exec.Command("/bin/sh", "-c", `trap '' "$1"; exec "$0"`, exe, ignored)
	}
	cmd.Env = append(os.Environ(), helperTask+"="+string(task))
	output = &bytes.Buffer{}
	cmd.Stdout, cmd.Stderr = output, output
	// exec resets a caught signal to its default but keeps an ignored one ignored, and a test run under
	// nohup or in a shell's background starts with some ignored.
	caught := make(chan os.Signal, 1)
	signal.Notify(caught, syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM)
	err = cmd.Start()
	signal.Stop(caught)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	return cmd, output
}

func awaitStarted(t *testing.T, dirs []string) {
	t.Helper()
	for _, dir := range dirs {
		for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			if _, err := os.Stat(filepath.Join(dir, "started")); err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("an adapter did not start")
			}
		}
	}
}

func requireDiedBy(t *testing.T, cmd *exec.Cmd, output *bytes.Buffer, sig syscall.Signal) {
	t.Helper()
	_ = cmd.Wait()
	if s, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); !ok || !s.Signaled() || s.Signal() != sig {
		t.Errorf("assure ended with %q; want death by %q\n%s", cmd.ProcessState, sig, output)
	}
}

func TestASignalEndsAssureOnlyAfterEveryRunHasCleanedUp(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		for _, parallel := range []int{1, 4} {
			t.Run(sig.String()+"/"+strconv.Itoa(parallel), func(t *testing.T) {
				t.Parallel()
				h := helper{Root: t.TempDir()}
				for i := range parallel {
					// The adapters stop at different times, so one run is done while another still cleans up.
					stop := "trap 'sleep 0." + strconv.Itoa(2*i) + "; exit 1' TERM\n"
					h.Dirs = append(h.Dirs, adapterDir(t, stop+scratchPrelude+"echo > started; wait"))
				}
				cmd, output := startHelper(t, h, "")
				awaitStarted(t, h.Dirs)
				if err := cmd.Process.Signal(sig); err != nil {
					t.Fatal(err)
				}
				requireDiedBy(t, cmd, output, sig)
				requireEmpty(t, h.Root)
				for _, dir := range h.Dirs {
					requireGroupGone(t, dir)
				}
			})
		}
	}
}

func TestASignalAtTheEndOfARunStillEndsAssure(t *testing.T) {
	t.Parallel()
	for range 10 {
		cmd, output := startHelper(t, helper{LateSignal: true}, "")
		requireDiedBy(t, cmd, output, syscall.SIGTERM)
		if t.Failed() {
			return
		}
	}
}

// signalIgnored sends sig to an assure that started with it ignored, then lets the adapter finish.
func signalIgnored(t *testing.T, name string, sig syscall.Signal) (state *os.ProcessState, output string) {
	t.Helper()
	h := helper{Root: t.TempDir(), Dirs: []string{adapterDir(t, scratchPrelude+"echo > started; await finish; echo response")}}
	cmd, out := startHelper(t, h, name)
	awaitStarted(t, h.Dirs)
	if err := cmd.Process.Signal(sig); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.Dirs[0], "finish"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	requireEmpty(t, h.Root)
	requireGroupGone(t, h.Dirs[0])
	return cmd.ProcessState, out.String()
}

func TestUnderNohupSIGHUPStaysIgnored(t *testing.T) {
	t.Parallel()
	if state, out := signalIgnored(t, "HUP", syscall.SIGHUP); !state.Success() || out != "response\n<nil>\n" {
		t.Errorf("assure ended with %s and printed %q; want it to finish its run", state, out)
	}
}

// A shell without job control starts `assure &` with SIGINT ignored.
func TestAssureEndsAfterASIGINTThatWasIgnoredWhenItStarted(t *testing.T) {
	t.Parallel()
	if state, out := signalIgnored(t, "INT", syscall.SIGINT); state.ExitCode() == helperHung {
		t.Errorf("assure still ran 30 seconds after it started, its adapter gone; it printed %q", out)
	}
}
