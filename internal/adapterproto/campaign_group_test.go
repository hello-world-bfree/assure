//go:build unix

package adapterproto

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Every process here ends within 60 seconds on its own, in case the test dies before the kill.
const groupPrelude = `echo $$ > leader.pid
await() { i=0; while [ ! -e "$1" ] && [ $i -lt 200 ]; do sleep 0.05; i=$((i+1)); done; }
`

const sleeper = `(echo > child.ready; exec sleep 60) >/dev/null 2>&1 &
echo $! > child.pid; await child.ready
`

const stubborn = `(trap '' TERM; echo > child.ready; exec sleep 60) >/dev/null 2>&1 &
echo $! > child.pid; await child.ready
`

func readPID(t *testing.T, dir, name string) int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatalf("the fake adapter did not get as far as starting its child: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 1 {
		t.Fatalf("%s holds %q: %v", name, data, err)
	}
	return pid
}

func awaitFile(t *testing.T, path string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(path); err == nil {
			return
		}
	}
	t.Errorf("%s never appeared", path)
}

func requireGroupGone(t *testing.T, dir string) {
	t.Helper()
	leader, child := readPID(t, dir, "leader.pid"), readPID(t, dir, "child.pid")
	alive := map[string]int{"the adapter's process group": -leader, "the adapter's child": child}
	for deadline := time.Now().Add(3 * time.Second); len(alive) > 0 && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		for what, pid := range alive {
			if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
				delete(alive, what)
			}
		}
	}
	for what, pid := range alive {
		t.Errorf("%s (%d) is still running after the campaign returned", what, pid)
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
			t.Logf("killing %d: %v", pid, err)
		}
	}
}

type ending struct {
	name    string
	script  string
	timeout time.Duration
	cancel  bool
}

var endings = []ending{
	{name: "timeout", script: "echo > started; wait", timeout: 2 * time.Second},
	{name: "cancellation", script: "echo > started; wait", timeout: time.Minute, cancel: true},
	{name: "normal exit", script: "echo '" + emptyCampaign + "'", timeout: time.Minute},
}

func runEnding(t *testing.T, script string, e ending) (string, time.Duration, error) {
	t.Helper()
	fakeAdapter(t, "go", groupPrelude+script+e.script)
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if e.cancel {
		go func() {
			awaitFile(t, filepath.Join(dir, "started"))
			cancel()
		}()
	}
	start := time.Now()
	_, err := runCampaign(ctx, dir, "go", campaignReq, e.timeout)
	return dir, time.Since(start), err
}

func TestCampaignLeavesNoProcessRunning(t *testing.T) {
	children := map[string]string{"child outlives the adapter": sleeper, "child ignores SIGTERM": stubborn}
	for name, script := range children {
		for _, e := range endings {
			t.Run(name+"/"+e.name, func(t *testing.T) {
				dir, _, err := runEnding(t, script, e)
				if normal := e.name == "normal exit"; normal != (err == nil) {
					t.Errorf("got error %v", err)
				}
				requireGroupGone(t, dir)
			})
		}
	}
}

func TestCampaignKillsAnAdapterThatIgnoresSIGTERM(t *testing.T) {
	for _, e := range endings[:2] {
		t.Run(e.name, func(t *testing.T) {
			dir, took, err := runEnding(t, "trap '' TERM\n"+stubborn, e)
			if err == nil || took > 15*time.Second {
				t.Errorf("returned after %s with %v; want an error once the 5 seconds after SIGTERM are over", took, err)
			}
			requireGroupGone(t, dir)
		})
	}
}

// The adapter's cleanup starts with its child's, so it finishes only if both got SIGTERM. It then
// takes 2 seconds, which is longer than the wait the other subcommands give.
const cleansUp = `(trap 'echo > child.cleaned; exit 0' TERM; echo > child.ready; sleep 60 & wait) >/dev/null 2>&1 &
child=$!
trap 'await child.cleaned; sleep 2; echo > cleaned; exit 1' TERM
echo $child > child.pid; await child.ready
`

func TestCampaignLetsTheGroupCleanUpOnSIGTERM(t *testing.T) {
	for _, e := range endings[:2] {
		t.Run(e.name, func(t *testing.T) {
			dir, _, err := runEnding(t, cleansUp, e)
			if err == nil {
				t.Error("a stopped campaign returned no error")
			}
			for _, f := range []string{"child.cleaned", "cleaned"} {
				if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
					t.Errorf("%s is missing: the group must get SIGTERM and 5 seconds to delete the copy of the work tree", f)
				}
			}
			requireGroupGone(t, dir)
		})
	}
}

// Unlike sleeper, this child inherits the adapter's stdout, so the pipe stays open after the exit.
const holdsStdout = `(echo > child.ready; exec sleep 60) 2>/dev/null &
echo $! > child.pid; await child.ready
`

const crashedCampaign = `{"protocol":1,"targets":[{"name":"FuzzDecode","path":"a/x_test.go","found_by":"coverage","status":"ran","seconds":1.5,"runs":1,"inputs":7}],"crashers":[{"target":"FuzzDecode","path":"a/x_test.go","counterexample":"{","reproduce":"go test ./a","reproduced":true,"seed":"9"}],"measurements":[],"tool_versions":{"go":"go1.27.5"},"pinned_by":{"go":"go.mod"}}`

func runHoldingStdout(t *testing.T, script string, timeout time.Duration) (string, Campaign, error) {
	t.Helper()
	fakeAdapter(t, "go", groupPrelude+holdsStdout+script)
	dir := t.TempDir()
	c, err := runCampaign(t.Context(), dir, "go", campaignReq, timeout)
	return dir, c, err
}

func requireCrashedCampaign(t *testing.T, got Campaign, err error) {
	t.Helper()
	inputs := int64(7)
	want := Campaign{
		Targets:      []CampaignTarget{{Name: "FuzzDecode", Path: "a/x_test.go", FoundBy: "coverage", Status: "ran", Seconds: 1.5, Runs: 1, Inputs: &inputs}},
		Crashers:     []Crasher{{Target: "FuzzDecode", Path: "a/x_test.go", Counterexample: "{", Reproduce: "go test ./a", Reproduced: true, Seed: "9"}},
		Measurements: []Measurement{},
		ToolVersions: map[string]string{"go": "go1.27.5"},
		PinnedBy:     map[string]string{"go": "go.mod"},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, %v; want %+v: an adapter that exited 0 keeps its response though a child held its stdout", got, err, want)
	}
}

func TestCampaignKeepsTheResponseWhenAChildHoldsStdout(t *testing.T) {
	dir, got, err := runHoldingStdout(t, "echo '"+crashedCampaign+"'", time.Minute)
	requireCrashedCampaign(t, got, err)
	requireGroupGone(t, dir)
}

func TestCampaignKeepsTheResponseWhenTheTimeoutPassesAfterTheExit(t *testing.T) {
	dir, got, err := runHoldingStdout(t, "echo '"+crashedCampaign+"'", 2*time.Second)
	requireCrashedCampaign(t, got, err)
	requireGroupGone(t, dir)
}

func TestCampaignStillFailsWhenAChildHoldsStdout(t *testing.T) {
	cases := map[string]struct{ script, want string }{
		"non-zero exit":      {"echo '" + crashedCampaign + "'; echo adapter-broke >&2; exit 3", "adapter-broke"},
		"schema violation":   {`echo '{"protocol":1,"targets":[]}'`, "violates the protocol"},
		"truncated response": {`printf '%s' '{"protocol":1,"targets":['`, "assure-adapter-go campaign"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			dir, got, err := runHoldingStdout(t, c.script, time.Minute)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("got %+v, %v; want an error mentioning %q", got, err, c.want)
			}
			requireGroupGone(t, dir)
		})
	}
}
