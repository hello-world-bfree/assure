//go:build unix

package main

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/hello-world-bfree/assure/internal/adapterkit"
)

// killGroup does what assure does after a campaign: Go's fuzz workers outlive the adapter briefly.
func killGroup(t *testing.T, pid int) {
	t.Helper()
	for range 250 {
		if err := syscall.Kill(-pid, syscall.SIGKILL); errors.Is(err, syscall.ESRCH) {
			return
		} else if err != nil {
			t.Errorf("kill group %d: %v", pid, err)
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Errorf("process group %d still exists", pid)
}

// startInterruptible starts a campaign and returns once started reports true.
func startInterruptible(t *testing.T, cmd *exec.Cmd, started func() bool) (done chan error) {
	t.Helper()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { killGroup(t, cmd.Process.Pid) })
	done = make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	waiting, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	for {
		if started() {
			return done
		}
		select {
		case err := <-done:
			t.Fatalf("the campaign ended before the signal: %v", err)
		case <-waiting.Done():
			t.Fatal("the campaign did not get to the point to interrupt")
		case <-time.After(2 * time.Millisecond):
		}
	}
}

func leftovers(t *testing.T, tmp string) []string {
	t.Helper()
	entries, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestCampaignInterruptedWhileFuzzing(t *testing.T) {
	t.Parallel()
	checkInterrupted(t, syscall.SIGTERM, quickFiles(t), fileAppears, 0)
}

func TestCampaignInterruptedDuringDiscovery(t *testing.T) {
	t.Parallel()
	files := quickFiles(t)
	files["hang/hang_test.go"] = hangSrc
	checkInterrupted(t, syscall.SIGINT, files, fileAppears, 0)
}

// Each delay after go creates its work directory lands in another step: loading, compiling, linking.
func TestCampaignInterruptedWhileBuilding(t *testing.T) {
	t.Parallel()
	for _, delay := range []time.Duration{0, 30 * time.Millisecond, 80 * time.Millisecond, 150 * time.Millisecond} {
		t.Run(delay.String(), func(t *testing.T) {
			t.Parallel()
			checkInterrupted(t, syscall.SIGTERM, quickFiles(t), goBuilds, delay)
		})
	}
}

func fileAppears(_, started string) bool {
	_, err := os.Stat(started)
	return err == nil
}

// goBuilds finds the work directory of a running go command wherever below tmp it is.
func goBuilds(tmp, _ string) bool {
	found := false
	_ = filepath.WalkDir(tmp, func(_ string, e fs.DirEntry, err error) error {
		if err == nil && strings.HasPrefix(e.Name(), "go-build") {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	return found
}

func checkInterrupted(t *testing.T, sig syscall.Signal, files map[string]string, ready func(tmp, started string) bool, delay time.Duration, env ...string) {
	t.Helper()
	root := campaignModule(t, files)
	before := treeState(t, root)
	started := filepath.Join(t.TempDir(), "started")
	cmd, tmp := campaignCall{root: root, scope: writeScope(t, adapterkit.Scope{{Path: "quick/quick.go"}}), budget: time.Minute,
		env: append(env, "STARTED="+started)}.command(t)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	done := startInterruptible(t, cmd, func() bool { return ready(tmp, started) })
	time.Sleep(delay)
	if left := leftovers(t, tmp); len(left) == 0 {
		t.Fatal("the campaign puts nothing in its TMPDIR, so finding nothing there afterwards would show nothing")
	}
	if err := cmd.Process.Signal(sig); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if ee, ok := errors.AsType[*exec.ExitError](err); !ok || ee.ExitCode() <= 0 {
			t.Errorf("exit %v; an interrupted campaign exits with a failure status, through its cleanup", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("still running 5 seconds after the signal; assure kills it then, and the copy stays")
	}
	if left := leftovers(t, tmp); len(left) > 0 {
		t.Errorf("left %v in the temporary directory", left)
	}
	killGroup(t, cmd.Process.Pid)
	if left := leftovers(t, tmp); len(left) > 0 {
		t.Errorf("a process that outlived the campaign left %v in the temporary directory", left)
	}
	if stdout.Len() > 0 {
		t.Errorf("an interrupted campaign printed a response: %s", stdout.String())
	}
	if after := treeState(t, root); after != before {
		t.Errorf("the campaign changed the work tree:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// slowTool stands between go and the compiler. Its -V=full calls only ask for the compiler's version.
const slowTool = `#!/bin/sh
case "$2" in -V=*) exec "$@" ;; esac
: >"$STARTED"
exec sleep 60
`

const litterSrc = `package litter

import (
	"os"
	"testing"
	"time"

	"example.com/m/quick"
	"pgregory.net/rapid"
)

func TestLitter(t *testing.T) {
	quick.Quick()
	for _, dir := range []string{os.TempDir(), os.Getenv("GOTMPDIR")} {
		if _, err := os.MkdirTemp(dir, "litter"); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(os.Getenv("STARTED"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Hour)
	rapid.Check(t, func(t *rapid.T) {})
}
`

// An interrupted go command or test never deletes its temporary files, so none may be in the
// directories the caller chose.
func TestCampaignInterruptedLeavesTheCallersGOTMPDIREmpty(t *testing.T) {
	t.Parallel()
	t.Run("compiling", func(t *testing.T) {
		t.Parallel()
		tool, goTmp := filepath.Join(t.TempDir(), "slowtool"), t.TempDir()
		if err := os.WriteFile(tool, []byte(slowTool), 0o755); err != nil {
			t.Fatal(err)
		}
		// Once the tool has started, go waits for it, so go is running when the signal arrives.
		checkInterrupted(t, syscall.SIGTERM, quickFiles(t), func(tmp, started string) bool {
			return fileAppears(tmp, started) && (goBuilds(tmp, "") || goBuilds(goTmp, ""))
		}, 0, "GOTMPDIR="+goTmp, "GOFLAGS=-toolexec="+tool)
		if left := leftovers(t, goTmp); len(left) > 0 {
			t.Errorf("go left %v in the caller's GOTMPDIR", left)
		}
	})
	t.Run("testing", func(t *testing.T) {
		t.Parallel()
		goTmp := t.TempDir()
		files := quickFiles(t)
		files["litter/litter_test.go"] = litterSrc
		checkInterrupted(t, syscall.SIGTERM, files, fileAppears, 0, "GOTMPDIR="+goTmp)
		if left := leftovers(t, goTmp); len(left) > 0 {
			t.Errorf("a test left %v in the caller's GOTMPDIR", left)
		}
	})
}

const lockedSrc = `package locked

import (
	"os"
	"path/filepath"
	"testing"

	"pgregory.net/rapid"
)

func TestLocked(t *testing.T) {
	dir := filepath.Join(os.TempDir(), "locked")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "file"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	rapid.Check(t, func(t *rapid.T) { t.Fatalf("always red") })
}
`

func TestCampaignSucceedsWhenItsCopyCannotBeDeleted(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root removes files from a read-only directory")
	}
	files := quickFiles(t)
	files["locked/locked_test.go"] = lockedSrc
	// TestLocked fails during discovery and no target reaches this scope, so nothing is fuzzed and
	// the campaign ends without using its budget.
	cmd, tmp := campaignCall{root: campaignModule(t, files), scope: writeScope(t, adapterkit.Scope{{Path: "absent.go"}}), budget: time.Minute}.command(t)
	var locked []string
	unlock := func() {
		err := filepath.WalkDir(tmp, func(p string, e fs.DirEntry, err error) error {
			if err == nil && e.IsDir() && e.Name() == "locked" {
				if info, err := e.Info(); err == nil && info.Mode().Perm() == 0o500 {
					locked = append(locked, p)
					return os.Chmod(p, 0o700)
				}
			}
			return err
		})
		if err != nil {
			t.Errorf("unlock: %v", err)
		}
	}
	// t.TempDir's own cleanup, which runs after this one, fails on a read-only directory.
	t.Cleanup(unlock)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	unlock()
	if len(locked) != 1 {
		t.Fatalf("read-only directories left: %v; without one, this test shows nothing (campaign: %v)\n%s", locked, err, stderr.String())
	}
	if err != nil {
		t.Fatalf("campaign: %v; a finished campaign succeeds although its copy stays\n%s", err, stderr.String())
	}
	wantTarget(t, decodeCampaign(t, stdout.Bytes()), "TestLocked", "locked/locked_test.go", "failing")
	if msg := stderr.String(); !strings.Contains(msg, locked[0]) {
		t.Errorf("stderr %q does not name %s, which the user has to delete", msg, locked[0])
	}
}

func TestRemoveTreeRetries(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root removes files from a read-only directory")
	}
	dir := filepath.Join(t.TempDir(), "campaign")
	writeFiles(t, dir, map[string]string{"locked/file": "x"})
	locked := filepath.Join(dir, "locked")
	if err := os.Chmod(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	unlocked := make(chan error, 1)
	time.AfterFunc(300*time.Millisecond, func() { unlocked <- os.Chmod(locked, 0o700) })
	err := adapterkit.RemoveTree(dir)
	if chmod := <-unlocked; chmod != nil {
		t.Fatal(chmod)
	}
	if err != nil {
		t.Fatalf("%v; a directory that cannot be removed for 0.3 seconds must not be left behind", err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("%s still exists (%v)", dir, err)
	}
}
