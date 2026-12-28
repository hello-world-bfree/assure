//go:build unix

package adapterproto

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"sync"
	"syscall"
	"time"
)

// An adapter needs time after SIGTERM to delete its copy of the work tree.
const campaignStopDelay = 5 * time.Second

func runGroup(cmd *exec.Cmd) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = campaignStopDelay
	if err := cmd.Start(); err != nil {
		return err
	}
	err := cmd.Wait()
	// The adapter can exit while a test process it started ignores SIGTERM.
	if kerr := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); kerr != nil && !errors.Is(kerr, syscall.ESRCH) {
		return errors.Join(err, fmt.Errorf("killing the adapter's process group: %w", kerr))
	}
	// Wait returns this only after a zero exit, when a leftover process still
	// holds stdout. The adapter had already written its whole response.
	if errors.Is(err, exec.ErrWaitDelay) {
		return nil
	}
	return err
}

var runTool = runGroup

// untilSignal runs f with a context that a stop signal ends, then lets the signal end assure as if it
// had not been caught. An adapter runs in its own process group, which a terminal does not signal.
func untilSignal(f func(context.Context)) {
	got := make(chan os.Signal, 1)
	for _, sig := range []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP} {
		// nohup ignores SIGHUP, and a shell without job control ignores SIGINT for a background job. Listening
		// would undo that, and the signal sent below would not end the process.
		if !signal.Ignored(sig) {
			signal.Notify(got, sig)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	finished := make(chan struct{})
	var caught os.Signal
	var wg sync.WaitGroup
	wg.Go(func() {
		select {
		case caught = <-got:
			cancel()
		case <-finished:
		}
	})
	f(ctx)
	close(finished)
	wg.Wait()
	signal.Stop(got)
	if caught == nil {
		select {
		case caught = <-got:
		default:
			return
		}
	}
	// While a parallel run is still cleaning up, its handler takes this signal. The last run to get
	// here has none left, so its signal ends the process.
	_ = syscall.Kill(syscall.Getpid(), caught.(syscall.Signal))
	select {}
}
