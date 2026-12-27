package adapterkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"syscall"
	"time"

	"github.com/hello-world-bfree/assure/internal/adapterproto"
)

// CampaignFunc runs one campaign in tmp, a directory that is deleted afterwards. It stops generating
// inputs at deadline, and returns early once ctx is done.
type CampaignFunc func(ctx context.Context, ca CampaignArgs, tmp string, deadline time.Time) (adapterproto.Campaign, error)

type campaignResponse struct {
	Protocol int `json:"protocol"`
	adapterproto.Campaign
}

// CampaignOp is an adapter's campaign subcommand.
func CampaignOp(name string, run CampaignFunc, args []string, stdout, stderr io.Writer) int {
	start := time.Now()
	fail := func(err error) {
		_, _ = fmt.Fprintf(stderr, "%s: campaign: %v\n", name, err)
	}
	ca, err := ParseCampaign(args)
	if err != nil {
		fail(err)
		return 2
	}
	// A signal must end the campaign through its deferred cleanup, or the copy stays in the temporary
	// directory.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	tmp, err := os.MkdirTemp("", "assure-campaign-*")
	if err != nil {
		fail(err)
		return 1
	}
	defer func() {
		// The findings of a finished campaign are worth more than a clean temporary directory.
		if err := RemoveTree(tmp); err != nil {
			fail(err)
		}
	}()
	c, err := run(ctx, ca, tmp, start.Add(ca.Budget))
	if ctx.Err() != nil {
		err = errors.New("interrupted")
	}
	if err == nil {
		err = json.NewEncoder(stdout).Encode(campaignResponse{Protocol: 1, Campaign: c})
	}
	if err != nil {
		fail(err)
		return 1
	}
	return 0
}

func EmptyCampaign() adapterproto.Campaign {
	return adapterproto.Campaign{
		Targets: []adapterproto.CampaignTarget{}, Crashers: []adapterproto.Crasher{},
		Measurements: []adapterproto.Measurement{},
		ToolVersions: map[string]string{}, PinnedBy: map[string]string{},
	}
}

// RemoveTree retries, because a process that a killed test tool started can still be writing into the
// directory for a moment.
func RemoveTree(dir string) error {
	var err error
	for range 20 {
		if err = os.RemoveAll(dir); err == nil {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return err
}

const maxLog = 1 << 20

type ExecResult struct {
	Code   int // -1 when a signal ended the process
	Output []byte
}

// interruptGrace is far longer than a signal takes to reach this process, even on a busy machine.
const interruptGrace = time.Second

// awaitInterrupt waits for ctx when the signal that ended the tool may have been sent to this process too.
// assure signals the whole process group, and the tool's death can be seen before ctx is done. A caller
// that then finds ctx alive would blame the target.
func awaitInterrupt(ctx context.Context, ended *exec.ExitError) {
	// Signal is -1 for a tool that exited by itself.
	ws, _ := ended.Sys().(syscall.WaitStatus)
	if ws.Signal() != syscall.SIGTERM && ws.Signal() != syscall.SIGINT {
		return
	}
	select {
	case <-ctx.Done():
	case <-time.After(interruptGrace):
	}
}

// RunLogged sends output to a file: with a pipe, Wait would block on a process the test left behind.
func RunLogged(ctx context.Context, cmd *exec.Cmd, log string) (res ExecResult, err error) {
	f, err := os.Create(log)
	if err != nil {
		return res, err
	}
	defer func() { err = errors.Join(err, f.Close(), os.Remove(log)) }()
	cmd.Stdout, cmd.Stderr = f, f
	err = cmd.Run()
	if ee, ok := errors.AsType[*exec.ExitError](err); ok {
		awaitInterrupt(ctx, ee)
		res.Code, err = ee.ExitCode(), nil
	}
	if err != nil {
		return res, err
	}
	info, err := f.Stat()
	if err != nil {
		return res, err
	}
	// The verdict is printed last.
	res.Output, err = io.ReadAll(io.NewSectionReader(f, max(0, info.Size()-maxLog), maxLog))
	return res, err
}

// NextRound sizes a property's next round to use a quarter of the time left, at the rate of the last.
func NextRound(inputs, limit int, took, left time.Duration) int {
	next := float64(inputs) * float64(left/4) / float64(max(took, time.Microsecond))
	return int(min(max(next, 1), float64(limit)))
}

func (t CoveredTarget) Reaches(s Scope) bool {
	for p, lines := range t.Lines {
		if slices.ContainsFunc(lines, func(l int) bool { return s.Contains(p, l) }) {
			return true
		}
	}
	return false
}
