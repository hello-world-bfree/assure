//go:build unix

package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

var buildAssure = sync.OnceValues(func() (string, error) {
	exe := filepath.Join(adapterBin, "assure")
	if out, err := exec.CommandContext(context.Background(), "go", "build", "-o", exe, ".").CombinedOutput(); err != nil {
		return "", errors.New(string(out))
	}
	return exe, nil
})

// The sleeps end every fake process within 60 seconds, in case the test dies before the kill.
const (
	fuzzChild = `(echo > "$d/child.ready"; exec sleep 50) >/dev/null 2>&1 &
`
	fuzzStubbornChild = `(trap '' TERM HUP INT; echo > "$d/child.ready"; exec sleep 50) >/dev/null 2>&1 &
`
	fuzzStarted = `echo $! > "$d/child.pid"; echo $$ > "$d/leader.pid"
i=0; while [ ! -e "$d/child.ready" ] && [ $i -lt 200 ]; do sleep 0.05; i=$((i+1)); done
echo > "$d/started"
`
	fuzzHang = fuzzStarted + "wait\n"
)

type fuzzProcess struct {
	cmd            *exec.Cmd
	stdout, stderr bytes.Buffer
}

func (f fuzzFixture) start(argv ...string) *fuzzProcess {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(f.t.Context(), 25*time.Second)
	f.t.Cleanup(cancel)
	p := &fuzzProcess{cmd: exec.CommandContext(ctx, argv[0], argv[1:]...)}
	p.cmd.Dir = f.root
	p.cmd.Env = append(os.Environ(), "PATH="+f.path(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull)
	p.cmd.Stdout, p.cmd.Stderr = &p.stdout, &p.stderr
	if err := p.cmd.Start(); err != nil {
		f.t.Fatal(err)
	}
	return p
}

func (f fuzzFixture) await(p *fuzzProcess, lang string) {
	f.t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(f.file(lang, "started")); err == nil {
			return
		}
	}
	if err := p.cmd.Process.Kill(); err != nil {
		f.t.Log(err)
	}
	f.t.Fatalf("the %s campaign never started: %v\n%s", lang, p.cmd.Wait(), p.stderr.String())
}

func (f fuzzFixture) signal(p *fuzzProcess, sig os.Signal) {
	f.t.Helper()
	if err := p.cmd.Process.Signal(sig); err != nil {
		f.t.Fatal(err)
	}
}

func (f fuzzFixture) requireExit(p *fuzzProcess, want int) {
	f.t.Helper()
	err := p.cmd.Wait()
	if got := p.cmd.ProcessState.ExitCode(); got != want {
		f.t.Errorf("assure ended with %v, want exit status %d\nstdout:\n%s\nstderr:\n%s", err, want, p.stdout.String(), p.stderr.String())
	}
}

func (f fuzzFixture) requireGone(lang string) {
	f.t.Helper()
	for _, name := range []string{"leader.pid", "child.pid"} {
		data, err := os.ReadFile(f.file(lang, name))
		if err != nil {
			f.t.Fatal(err)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
		if err != nil || pid <= 1 {
			f.t.Fatalf("%s holds %q: %v", name, data, err)
		}
		gone := false
		for deadline := time.Now().Add(3 * time.Second); !gone && time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
			gone = errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
		}
		if gone {
			continue
		}
		f.t.Errorf("%s: process %d is still running after assure exited", name, pid)
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
			f.t.Logf("killing %d: %v", pid, err)
		}
	}
}

func assureBinary(t *testing.T) string {
	t.Helper()
	exe, err := buildAssure()
	if err != nil {
		t.Fatalf("building assure: %v", err)
	}
	// A child starts with SIGHUP ignored when the test runs under nohup, unless the test catches it.
	c := make(chan os.Signal, 1)
	signal.Notify(c, syscall.SIGHUP)
	t.Cleanup(func() { signal.Stop(c) })
	return exe
}

func TestFuzzSignalStopsEveryProcess(t *testing.T) {
	exe := assureBinary(t)
	children := map[string]string{"plain child": fuzzChild, "child that ignores signals": fuzzStubbornChild}
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		for name, child := range children {
			t.Run(sig.String()+"/"+name, func(t *testing.T) {
				t.Parallel()
				f := newFuzzFixture(t, "xx")
				writeAt(t, f.file("xx", "campaign.sh"), child+fuzzHang)
				before := gitIn(t, f.root, "status", "--porcelain")
				p := f.start(exe, "fuzz", "p")
				f.await(p, "xx")
				f.signal(p, sig)
				f.requireExit(p, 1)
				f.requireGone("xx")
				if after := gitIn(t, f.root, "status", "--porcelain"); after != before {
					t.Errorf("the interrupted campaign changed git status from %q to %q", before, after)
				}
			})
		}
	}
}

func TestFuzzSignalKeepsTheLanguagesAlreadyFuzzed(t *testing.T) {
	exe := assureBinary(t)
	t.Parallel()
	f := newFuzzFixture(t, "xx", "yy")
	f.respond("xx", crashing("xx", "A"))
	writeAt(t, f.file("yy", "campaign.sh"), fuzzChild+fuzzHang)
	p := f.start(exe, "fuzz", "p")
	f.await(p, "yy")
	f.signal(p, syscall.SIGINT)
	f.requireExit(p, 1)
	f.requireGone("yy")
	lines := strings.Split(strings.TrimSuffix(p.stdout.String(), "\n"), "\n")
	if got := targetLine(t, lines, "xx", crashing("xx", "A").Targets[0]); got[0] != "crashed" {
		t.Errorf("xx printed %q, want its crasher", got)
	}
	if !strings.Contains(p.stdout.String(), "\nfuzz: yy ") {
		t.Errorf("the summary does not name yy, which was interrupted:\n%s", p.stdout.String())
	}
	f.checkLastLine(lines, "1 finding")
}

func TestFuzzKeepsRunningWhenSIGHUPWasIgnored(t *testing.T) {
	exe := assureBinary(t)
	t.Parallel()
	f := newFuzzFixture(t, "xx")
	writeAt(t, f.file("xx", "campaign.sh"), fuzzChild+fuzzStarted+`i=0; while [ ! -e "$d/release" ] && [ $i -lt 400 ]; do sleep 0.05; i=$((i+1)); done
`)
	p := f.start("/bin/sh", "-c", `trap '' HUP; exec "$0" "$@"`, exe, "fuzz", "p")
	f.await(p, "xx")
	f.signal(p, syscall.SIGHUP)
	time.Sleep(200 * time.Millisecond)
	writeAt(t, f.file("xx", "release"), "")
	f.requireExit(p, 0)
	f.requireGone("xx")
	f.checkLastLine(strings.Split(strings.TrimSuffix(p.stdout.String(), "\n"), "\n"), "0 findings")
}
