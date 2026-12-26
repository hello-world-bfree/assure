//go:build unix

package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/hello-world-bfree/assure/internal/adapterkit"
)

// ended reports whether a process is gone, or is a zombie that its new parent has not reaped.
func ended(pid int) bool {
	for range 100 {
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return true
		}
		if stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat"); err == nil && strings.Contains(string(stat), ") Z ") {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

// The share of a target ends while its worker is stuck. The next target must not share a core with it.
func TestCampaignKillsAStuckWorker(t *testing.T) {
	t.Parallel()
	f := fakeUnits(t, []string{""}, withCoverage, map[string]string{"tests/a.test.ts": fakeFile(t, fakeTest{Lines: []int{2}, HangIn: 3})})
	rec := t.TempDir()
	got := campaignCall{campaignFixture: f, scope: scopedA, record: rec, budget: 8 * time.Second}.run(t)
	got.wantTargets(t, map[string]string{"tests/a.test.ts": "ran"})
	if x := got.targets["tests/a.test.ts"]; x.Runs != 1 {
		t.Errorf("%+v; the round cut off by the end of the share does not count", x)
	}
	checkGone(t, filepath.Join(rec, "worker.pid"))
}

func TestCampaignInterrupted(t *testing.T) {
	t.Parallel()
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT} {
		for during, process := range map[string]int{"discovery": 1, "a round": 2} {
			t.Run(sig.String()+" during "+during, func(t *testing.T) {
				t.Parallel()
				f := fakeUnits(t, []string{""}, withCoverage, map[string]string{"tests/a.test.ts": fakeFile(t, fakeTest{Lines: []int{2}, HangIn: process})})
				checkInterrupted(t, campaignCall{campaignFixture: f, scope: scopedA}, sig, "worker.pid", false)
			})
		}
	}
}

// assure signals the adapter's whole process group, and then kills what is left of it.
func TestCampaignInterruptedInRealVitest(t *testing.T) {
	t.Parallel()
	for name, group := range map[string]bool{"adapter only": false, "process group": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := realUnits(t, []string{""}, tsUnit("", withSetup, map[string]string{
				"tests/stuck.test.ts": tsImports + "test(\"stuck\", () => { rare(1); if (nth(\"stuck\") > 1) { record(\"stuck.pid\", process.pid); for (;;); } });\n",
			}))
			checkInterrupted(t, campaignCall{campaignFixture: f, scope: scopedRare}, syscall.SIGTERM, "stuck.pid", group)
		})
	}
}

func checkInterrupted(t *testing.T, c campaignCall, sig syscall.Signal, started string, group bool) {
	t.Helper()
	defer holdCampaignSlot()()
	c.record, c.budget = t.TempDir(), time.Minute
	started = filepath.Join(c.record, started)
	tree := treeState(t, c.root)
	cmd, tmp := c.command(t)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	done := startUntil(t, cmd, started)
	if left, err := os.ReadDir(tmp); err != nil || len(left) == 0 {
		t.Fatalf("the campaign keeps nothing in its TMPDIR (%v), so finding nothing there afterwards would show nothing", err)
	}
	pid := cmd.Process.Pid
	if group {
		pid = -pid
	}
	if err := syscall.Kill(pid, sig); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if ee, ok := errors.AsType[*exec.ExitError](err); !ok || ee.ExitCode() != 1 {
			t.Errorf("%v; an interrupted campaign exits 1, through its cleanup\n%s", err, stderr.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("still running 5 seconds after the signal; assure kills it then, and the copy stays")
	}
	checkGone(t, started)
	if left, err := os.ReadDir(tmp); err != nil || len(left) > 0 {
		t.Errorf("left %v in the temporary directory (%v)", left, err)
	}
	if stdout.Len() > 0 {
		t.Errorf("an interrupted campaign printed a response: %s", stdout.String())
	}
	wantSameState(t, "work tree", tree, treeState(t, c.root))
}

// startUntil starts cmd in a process group of its own and returns once the file started has content.
func startUntil(t *testing.T, cmd *exec.Cmd, started string) (done chan error) {
	t.Helper()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			t.Errorf("kill process group %d: %v", cmd.Process.Pid, err)
		}
	})
	done = make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	for deadline := time.Now().Add(40 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if info, err := os.Stat(started); err == nil && info.Size() > 0 {
			return done
		}
		select {
		case err := <-done:
			t.Fatalf("the campaign ended before the signal: %v", err)
		default:
		}
	}
	t.Fatal("the campaign did not get to the point to interrupt")
	return nil
}

func TestKillTreeKillsGrandchildren(t *testing.T) {
	rec := t.TempDir()
	cmd := exec.Command("sh", "-c", `sleep 60 & echo $! >"$RECORD/pids"; sh -c 'sleep 60 & echo $! >>"$RECORD/pids"; echo done >"$RECORD/ready"; wait'; wait`)
	cmd.Env = append(os.Environ(), "RECORD="+rec)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	for range 500 {
		if adapterkit.Exists(filepath.Join(rec, "ready")) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := killTree(cmd.Process); err != nil {
		t.Error(err)
	}
	if err := cmd.Wait(); err == nil {
		t.Error("the process exited 0; it was not killed")
	}
	checkGone(t, filepath.Join(rec, "pids"))
}
