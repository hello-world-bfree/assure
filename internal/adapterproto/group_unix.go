//go:build unix

package adapterproto

import (
	"errors"
	"fmt"
	"os/exec"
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
