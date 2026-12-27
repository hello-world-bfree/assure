//go:build unix

package adapterkit

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/hello-world-bfree/assure/internal/adapterproto"
)

// A signal cancels the campaign instead of ending the process, so its directory is deleted. What the
// campaign returned by then is incomplete, and is not printed even without an error.
func TestCampaignOpInterrupted(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			args, tmp := campaignArguments(t)
			var stdout, stderr bytes.Buffer
			code := CampaignOp("the-adapter", func(ctx context.Context, _ CampaignArgs, dir string, _ time.Time) (adapterproto.Campaign, error) {
				if err := os.WriteFile(filepath.Join(dir, "file"), nil, 0o644); err != nil {
					t.Error(err)
				}
				if err := syscall.Kill(os.Getpid(), sig); err != nil {
					t.Error(err)
				}
				select {
				case <-ctx.Done():
				case <-time.After(10 * time.Second):
					t.Error("the signal did not cancel the campaign")
				}
				return EmptyCampaign(), nil
			}, args, &stdout, &stderr)
			if code != 1 || stdout.Len() > 0 || !strings.Contains(stderr.String(), "interrupted") {
				t.Errorf("exit %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
			}
			wantEmpty(t, tmp)
		})
	}
}

func TestCampaignOpKeepsAFinishedCampaignItCannotCleanUpAfter(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root removes files from a read-only directory")
	}
	args, _ := campaignArguments(t)
	var locked string
	t.Cleanup(func() {
		if err := os.Chmod(locked, 0o700); err != nil {
			t.Error(err)
		}
	})
	var stdout, stderr bytes.Buffer
	code := CampaignOp("the-adapter", func(_ context.Context, _ CampaignArgs, dir string, _ time.Time) (adapterproto.Campaign, error) {
		locked = filepath.Join(dir, "locked")
		if err := os.MkdirAll(filepath.Join(locked, "file"), 0o755); err != nil {
			t.Error(err)
		}
		return EmptyCampaign(), os.Chmod(locked, 0o500)
	}, args, &stdout, &stderr)
	if code != 0 || stdout.Len() == 0 || !strings.Contains(stderr.String(), locked) {
		t.Errorf("exit %d, stdout %q, stderr %q; the findings are kept, and stderr names what is left", code, stdout.String(), stderr.String())
	}
}

// assure signals the adapter and the tool it runs together, and the tool's death can be seen first. The
// caller must still find ctx done, or it blames the target for the signal.
func TestRunLoggedSeesTheInterruptThatEndedTheTool(t *testing.T) {
	t.Parallel()
	for _, sig := range []string{"TERM", "INT"} {
		t.Run(sig, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			time.AfterFunc(300*time.Millisecond, cancel)
			res, err := RunLogged(ctx, shell(t, "kill -"+sig+" $$"), filepath.Join(t.TempDir(), "log"))
			if err != nil || res.Code != -1 {
				t.Fatalf("code %d, %v; want -1, a death by signal", res.Code, err)
			}
			if ctx.Err() == nil {
				t.Error("returned before the interrupt arrived")
			}
		})
	}
}

type watchedContext struct {
	context.Context
	awaited atomic.Bool
}

func (c *watchedContext) Done() <-chan struct{} {
	c.awaited.Store(true)
	return c.Context.Done()
}

// Waiting here would use up a target's share, and a crasher found at its end would be lost.
func TestRunLoggedAwaitsNoInterruptAfterOtherEndings(t *testing.T) {
	t.Parallel()
	for _, script := range []string{"exit 0", "exit 1", "exit 143", "kill -KILL $$", "kill -ABRT $$"} {
		t.Run(script, func(t *testing.T) {
			t.Parallel()
			ctx := &watchedContext{Context: t.Context()}
			if _, err := RunLogged(ctx, shell(t, script), filepath.Join(t.TempDir(), "log")); err != nil {
				t.Fatal(err)
			}
			if ctx.awaited.Load() {
				t.Error("waited for an interrupt")
			}
		})
	}
}
