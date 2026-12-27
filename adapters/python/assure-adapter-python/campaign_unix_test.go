//go:build unix

package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// signalGroup signals the adapter and the pytest process it started, as assure does.
func signalGroup(t *testing.T, pid int, sig syscall.Signal) {
	t.Helper()
	if err := syscall.Kill(-pid, sig); err != nil && !errors.Is(err, syscall.ESRCH) {
		t.Errorf("signal process group %d: %v", pid, err)
	}
}

func groupEnds(pid int) bool {
	for range 100 {
		if errors.Is(syscall.Kill(-pid, 0), syscall.ESRCH) {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

// In process HANG_IN the property says it has started, and then takes longer than any campaign.
const hangingPy = pyImports + `@given(numbers)
def test_hangs(n):
    rare(n)
    if process("hangs") == int(os.environ["HANG_IN"]):
        record("started", os.getpid())
        time.sleep(3600)
`

// In its share, the scan says that it has started once it lowers days, after the base point and a step.
const hangingScanPy = `import os
import time

from record import process, record
from src.stages.rounding import rare

POINTS = {"p": {"days": 1}}
STEPS = {"days": 1}
runs = []


def run(point):
    rare(1)
    runs.append(point["days"])
    if process("hangs") == 2 and len(runs) == 3:
        record("scanned", runs)
        record("started", os.getpid())
        time.sleep(3600)
    return {"days": point["days"]}
`

func TestCampaignInterrupted(t *testing.T) {
	t.Parallel()
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT} {
		for during, process := range map[string]string{"discovery": "1", "a round": "2"} {
			t.Run(sig.String()+" during "+during, func(t *testing.T) {
				t.Parallel()
				checkInterrupted(t, sig, "tests/test_hangs.py", hangingPy, "HANG_IN="+process)
			})
		}
		t.Run(sig.String()+" during a step of a scan", func(t *testing.T) {
			t.Parallel()
			rec := checkInterrupted(t, sig, "tests/hangs_sensitivity.py", hangingScanPy)
			if ran := readFile(t, filepath.Join(rec, "scanned")); ran != "[1, 2, 0]\n" {
				t.Errorf("the signal came after runs with days %s, want the base point and the step up", ran)
			}
		})
	}
}

// checkInterrupted returns the directory that the target recorded in.
func checkInterrupted(t *testing.T, sig syscall.Signal, file, src string, env ...string) (rec string) {
	t.Helper()
	f := newCampaignFixture(t, []string{""}, "", pyUnit("", map[string]string{file: src}))
	defer holdCampaignSlot()()
	tree, venv := treeState(t, f.root), venvState(t, f.venv)
	rec = t.TempDir()
	cmd, tmp := campaignCall{campaignFixture: f, scope: scopedRare, record: rec, budget: time.Minute, env: env}.command(t)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	done := startUntil(t, cmd, filepath.Join(rec, "started"))
	if left, err := os.ReadDir(tmp); err != nil || len(left) == 0 {
		t.Fatalf("the campaign keeps nothing in its TMPDIR (%v), so finding nothing there afterwards would show nothing", err)
	}
	signalGroup(t, cmd.Process.Pid, sig)
	select {
	case err := <-done:
		if ee, ok := errors.AsType[*exec.ExitError](err); !ok || ee.ExitCode() != 1 {
			t.Errorf("%v; an interrupted campaign exits 1, through its cleanup\n%s", err, stderr.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("still running 5 seconds after the signal; assure kills it then, and the copy stays")
	}
	if !groupEnds(cmd.Process.Pid) {
		t.Error("a process of the campaign is still running")
	}
	if left, err := os.ReadDir(tmp); err != nil || len(left) > 0 {
		t.Errorf("left %v in the temporary directory (%v)", left, err)
	}
	if stdout.Len() > 0 {
		t.Errorf("an interrupted campaign printed a response: %s", stdout.String())
	}
	wantSameState(t, "work tree", tree, treeState(t, f.root))
	wantSameState(t, "virtualenv", venv, venvState(t, f.venv))
	return rec
}

// startUntil starts cmd in a process group of its own and returns once the file started exists.
func startUntil(t *testing.T, cmd *exec.Cmd, started string) (done chan error) {
	t.Helper()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { signalGroup(t, cmd.Process.Pid, syscall.SIGKILL) })
	done = make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	for deadline := time.Now().Add(40 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(started); err == nil {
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
