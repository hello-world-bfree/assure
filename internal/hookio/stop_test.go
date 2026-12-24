package hookio

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/hello-world-bfree/assure/internal/app"
	"github.com/hello-world-bfree/assure/internal/core"
)

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-c", "user.email=t@t", "-c", "user.name=t"}, args...)...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func goFixture(t *testing.T) string {
	t.Helper()
	return goFixtureWith(t, nil)
}

func goFixtureWith(t *testing.T, before func(root string)) string {
	t.Helper()
	root := fixture(t)
	setPath(t, "go")
	writeFile(t, root, ".gitignore", ".assure/state/\n")
	writeFile(t, root, "go.mod", "module example.com/m\n\ngo 1.26\n")
	writeFile(t, root, "p/p.go", "package p\n\nfunc One() int { return 1 }\n")
	if before != nil {
		before(root)
	}
	gitIn(t, root, "init", "-q")
	gitIn(t, root, "add", "-A")
	gitIn(t, root, "commit", "-qm", "init")
	hook("session-start", payload(t, "session-start-startup", root, nil))
	return root
}

func stopWith(t *testing.T, root string, active bool) (int, map[string]any) {
	t.Helper()
	name := "stop-first"
	if active {
		name = "stop-after-block"
	}
	code, out, _ := hook("stop", payload(t, name, root, nil))
	return code, out
}

func TestStopBlocksOnFailingTest(t *testing.T) {
	root := goFixture(t)
	writeFile(t, root, "p/p_test.go", "package p\n\nimport \"testing\"\n\nfunc TestOne(t *testing.T) { t.Fatal(\"one is not two\") }\n")
	code, out := stopWith(t, root, false)
	reason, _ := out["reason"].(string)
	if code != 2 || out["decision"] != "block" || !strings.Contains(reason, "TestOne") || !strings.Contains(reason, "attempt 1 of 3") {
		t.Fatalf("got %d %v", code, out)
	}
}

func TestStopAllowsCleanChange(t *testing.T) {
	root := goFixture(t)
	writeFile(t, root, "p/p.go", "package p\n\nfunc One() int { return 2 - 1 }\n")
	if code, out := stopWith(t, root, false); code != 0 || out != nil {
		t.Fatalf("got %d %v", code, out)
	}
}

func TestStopAllowsWaiverAndManifestEdits(t *testing.T) {
	root := goFixture(t)
	writeFile(t, root, ".assure/waivers.yaml", "[] # edited through Bash\n")
	writeFile(t, root, "assurance.yaml", manifest+"# edited by the agent\n")
	if code, out := stopWith(t, root, false); code != 0 || out != nil {
		t.Fatalf("got %d %v; no file is protected, so an edit that breaks no objective must stop silently", code, out)
	}
}

func TestStopReportsEscalatedFailureWithoutBlocking(t *testing.T) {
	root := goFixture(t)
	writeFile(t, root, "p/p_test.go", "package p\n\nimport \"testing\"\n\nfunc TestOne(t *testing.T) { t.Fatal(\"no\") }\n")
	for i := range 4 {
		stopWith(t, root, i > 0)
	}
	for i := range 2 {
		code, out := stopWith(t, root, false)
		if msg, _ := out["systemMessage"].(string); code != 0 || out["decision"] != nil || !strings.Contains(msg, "TestOne") {
			t.Fatalf("prompt %d after escalation: got %d %v", i+1, code, out)
		}
	}
}

func TestStopAllowsMissingAdapterNamingIt(t *testing.T) {
	root := goFixture(t)
	writeFile(t, root, "p/p.go", "package p\n\nfunc One() int { return 2 - 1 }\n")
	t.Setenv("PATH", "/usr/bin:/bin")
	code, out := stopWith(t, root, false)
	if msg, _ := out["systemMessage"].(string); code != 0 || out["decision"] != nil || !strings.Contains(msg, "install assure-adapter-go on PATH") {
		t.Fatalf("missing adapter: got %d %v", code, out)
	}
}

func TestStopEscalatesAfterThreeBlocks(t *testing.T) {
	root := goFixture(t)
	writeFile(t, root, "p/p_test.go", "package p\n\nimport \"testing\"\n\nfunc TestOne(t *testing.T) { t.Fatal(\"no\") }\n")
	for i := range 3 {
		code, out := stopWith(t, root, i > 0)
		reason, _ := out["reason"].(string)
		if attempt := fmt.Sprintf("attempt %d of 3", i+1); code != 2 || out["decision"] != "block" || !strings.Contains(reason, attempt) {
			t.Fatalf("stop %d: got %d %v; want a block saying %q, because stop_hook_active true continues the consecutive count", i+1, code, out, attempt)
		}
	}
	code, out := stopWith(t, root, true)
	msg, _ := out["systemMessage"].(string)
	if code != 0 || out["decision"] != nil || !strings.Contains(msg, "still fail after 3 attempts") {
		t.Fatalf("stop 4: got %d %v", code, out)
	}
}

func FuzzStopRejectsUndecodableInput(f *testing.F) {
	root := fixture(f)
	for _, name := range []string{"stop-first", "stop-after-block"} {
		f.Add(payload(f, name, root, nil))
	}
	f.Add([]byte(`{"session_id":`))
	f.Add([]byte(`{"hook_event_name":"Stop","cwd":"relative","session_id":"s"}`))
	f.Add([]byte(`{"hook_event_name":"Stop","cwd":"` + root + `","session_id":"a/b"}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		in, err := parse(bytes.NewReader(data))
		if err == nil {
			err = validate("stop", in)
		}
		if err == nil {
			return
		}
		var out, errb bytes.Buffer
		code := Run("stop", bytes.NewReader(data), &out, &errb)
		var o map[string]any
		if code != 2 || json.Unmarshal(out.Bytes(), &o) != nil || o["decision"] != "block" {
			t.Fatalf("Stop input %q failed validation (%v) but got exit %d, output %q; it must block, never allow silently", data, err, code, out.String())
		}
	})
}

func TestStopIgnoresExpiredWaiver(t *testing.T) {
	root := goFixtureWith(t, func(root string) {
		writeFile(t, root, ".assure/"+core.WaiversFile, "- {objective: VER-TESTS-PASS, scope: '**', rationale: expired long before this test ran, approver: owner, expires: 2000-01-01}\n")
	})
	writeFile(t, root, "p/p.go", "package p\n\nfunc One() int { return 2 - 1 }\n")
	if code, out := stopWith(t, root, false); code != 0 || out != nil {
		t.Fatalf("expired waiver blocked stopping: %d %v", code, out)
	}
}

func stopInputGen(t *rapid.T) stopInput {
	return stopInputGenFrom(t, nil)
}

func stopInputGenFrom(t *rapid.T, flaky []app.Result) stopInput {
	var in stopInput
	errs := []error{
		fmt.Errorf("lookup: %w", core.ErrAdapterUnstartable),
		fmt.Errorf("adapter exited 1"),
	}
	for i := range rapid.IntRange(0, 4).Draw(t, "results") {
		if len(flaky) > 0 && rapid.Bool().Draw(t, "flaky") {
			res := rapid.SampledFrom(flaky).Draw(t, "flaky result")
			res.ID = fmt.Sprintf("OBJ-%d", i)
			in.rep.Results = append(in.rep.Results, res)
			continue
		}
		res := app.Result{Lang: "l",
			ID:     fmt.Sprintf("OBJ-%d", i),
			Status: rapid.SampledFrom([]core.Status{core.Pass, core.Fail, core.AdvisoryFail}).Draw(t, "status")}
		for range rapid.IntRange(0, 2).Draw(t, "errs") {
			res.Errs = append(res.Errs, rapid.SampledFrom(errs).Draw(t, "err"))
		}
		res.Details = []string{"detail"}
		in.rep.Results = append(in.rep.Results, res)
	}
	in.rep.Changed = 1
	in.active = rapid.Bool().Draw(t, "active")
	return in
}

func TestNoSilentAllowOfAFailingStop(t *testing.T) {
	flaky := flakyPool(t)
	rapid.Check(t, func(t *rapid.T) {
		var state core.StopState
		for range rapid.IntRange(0, 6).Draw(t, "prior") {
			state, _ = decideStop(stopInputGenFrom(t, flaky), state)
		}
		in := stopInputGenFrom(t, flaky)
		_, resp := decideStop(in, state)
		if !in.rep.Blocking() {
			if resp.out != nil {
				t.Fatalf("passing stop produced output %+v", resp.out)
			}
			return
		}
		if resp.out == nil {
			t.Fatal("failing stop allowed silently")
		}
		text := resp.out.SystemMessage
		if resp.out.Decision == "block" {
			text = resp.out.Reason
		} else if resp.code != 0 || text == "" {
			t.Fatalf("allow of a failing stop: code %d, message %q", resp.code, text)
		}
		for _, res := range in.rep.Results {
			if res.Status == core.Fail && !strings.Contains(text, res.ID) {
				t.Fatalf("message does not name failing %s:\n%s", res.ID, text)
			}
		}
	})
}
