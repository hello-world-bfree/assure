package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/hello-world-bfree/assure/internal/adapterkit"
	"github.com/hello-world-bfree/assure/internal/adapterproto"
)

const (
	defaultExamples = 100
	// Hypothesis remembers every example it tried, so an unlimited round would exhaust memory.
	maxExamples = 50_000
	// Must fit, for the last target, in the 60 seconds assure allows after the budget.
	replayTimeout = 20 * time.Second
)

func fuzzAll(ctx context.Context, ca adapterkit.CampaignArgs, ready []pyTarget, deadline time.Time, out *adapterproto.Campaign) {
	shares := adapterkit.NewShares(ready, func(t pyTarget) bool { return t.near }, deadline, ca.Seed, time.Now)
	shares.First = pyTarget.isScan
	for ctx.Err() == nil {
		t, share, ok := shares.Next()
		if !ok {
			break
		}
		if t.isScan() {
			rep, measured := t.scanShare(ctx, share)
			out.Targets, out.Measurements = append(out.Targets, rep), append(out.Measurements, measured...)
			continue
		}
		rep, crash := t.fuzz(ctx, ca, share)
		out.Targets = append(out.Targets, rep)
		if crash != nil {
			out.Crashers = append(out.Crashers, *crash)
		}
	}
	for _, t := range shares.Dropped() {
		out.Targets = append(out.Targets, t.report("not-run", fmt.Sprintf("the budget left less than %s for each target", adapterkit.MinShare)))
	}
}

// outcome is what one target's share produced. runs counts completed rounds, the failing one included.
type outcome struct {
	runs    int
	inputs  *int64
	reason  string
	failure *failure
}

type failure struct {
	name string // the test to replay, with its parameters
	text string // "" when the share ended while Hypothesis was shrinking
	died bool   // the input ended the pytest run
}

func (t pyTarget) fuzz(ctx context.Context, ca adapterkit.CampaignArgs, share time.Duration) (adapterproto.CampaignTarget, *adapterproto.Crasher) {
	start := time.Now()
	t.u.logs++
	storage := filepath.Join(t.u.dir, "storage-"+strconv.Itoa(t.u.logs))
	o, err := t.rounds(ctx, ca, storage, start.Add(share))
	rep := t.report("ran", "")
	rep.Seconds = time.Since(start).Seconds()
	var crash *adapterproto.Crasher
	if err == nil && o.failure != nil {
		if crash = t.crasher(ctx, ca, storage, *o.failure); crash != nil && o.failure.text == "" {
			o.runs++
		}
	}
	switch {
	case err != nil:
		rep.Status, rep.Reason = "not-run", err.Error()
	case o.runs == 0:
		rep.Status, rep.Reason = "not-run", o.reason
	default:
		rep.Runs, rep.Inputs = o.runs, o.inputs
	}
	return rep, crash
}

func (t pyTarget) rounds(ctx context.Context, ca adapterkit.CampaignArgs, storage string, end time.Time) (outcome, error) {
	o := outcome{reason: "one run takes longer than its share of the budget"}
	run, cancel := context.WithDeadline(ctx, end)
	defer cancel()
	args := append(t.u.withoutCoverage(), t.file()+"::"+t.name)
	for n, examples := 0, defaultExamples; run.Err() == nil; n++ {
		start := time.Now()
		log, res, err := t.u.pytest(run, []string{
			"HYPOTHESIS_STORAGE_DIRECTORY=" + storage,
			"ASSURE_CAMPAIGN_SEED=" + strconv.FormatUint(adapterkit.RunSeed(ca.Seed, t.path, t.name, n), 10),
			"ASSURE_CAMPAIGN_EXAMPLES=" + strconv.Itoa(examples),
		}, args...)
		if run.Err() != nil {
			break
		}
		if err != nil {
			return o, err
		}
		if o.failure, err = t.verdict(log, res); err != nil {
			return outcome{reason: err.Error()}, nil
		}
		o.runs++
		if n, ok := log.inputs(); ok {
			if o.inputs == nil {
				o.inputs = new(int64)
			}
			*o.inputs += n
		}
		if o.failure != nil {
			return o, nil
		}
		examples = adapterkit.NextRound(examples, maxExamples, time.Since(start), time.Until(end))
	}
	if ctx.Err() == nil {
		saved, err := savedExamples(storage)
		if err != nil {
			return o, err
		}
		if len(saved) > 0 {
			o.failure = &failure{name: t.name}
		}
	}
	return o, nil
}

// verdict reads a completed round. err is why the round does not count as one.
func (t pyTarget) verdict(log campaignLog, res adapterkit.ExecResult) (*failure, error) {
	failed, ok := log.failure()
	last, died := log.unfinished()
	switch {
	case ok && failed.When == "setup":
		return nil, errors.New("its setup failed: " + adapterkit.CapText([]byte(failed.Text)))
	case ok:
		return &failure{name: selection(log, failed.ID, t.name), text: failed.Text}, nil
	case died:
		return &failure{name: selection(log, last.ID, t.name), text: exited(res).Error(), died: true}, nil
	case len(log.results) == 0:
		return nil, exited(res)
	case !log.passed():
		return nil, errors.New("the test skips itself or is marked as an expected failure")
	}
	return nil, nil
}

func selection(log campaignLog, id, name string) string {
	for _, c := range log.collected {
		if c.ID == id {
			return c.Select
		}
	}
	return name
}

// examplesDir is where Hypothesis keeps its database inside its storage directory.
const examplesDir = "examples"

// savedExamples reads the example database, keyed by path below the storage directory.
func savedExamples(storage string) (map[string][]byte, error) {
	out := map[string][]byte{}
	err := filepath.WalkDir(filepath.Join(storage, examplesDir), func(p string, e fs.DirEntry, err error) error {
		if err != nil || !e.Type().IsRegular() {
			return err
		}
		data, err := os.ReadFile(p)
		out[adapterkit.RelSlash(storage, p)] = data
		return err
	})
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	return out, err
}

var objectAddress = regexp.MustCompile(` at 0x[0-9a-f]+>`)

// counterexample keeps what pytest marks as the error: the exception and the falsifying example. A
// method's example shows its test object, whose address would make each report of it look new.
func counterexample(text string) string {
	text = objectAddress.ReplaceAllString(text, ">")
	var out []string
	for l := range strings.SplitSeq(text, "\n") {
		if e, ok := strings.CutPrefix(l, "E"); ok && (e == "" || e[0] == ' ') {
			out = append(out, strings.TrimPrefix(e, "   "))
		}
	}
	if s := strings.Join(out, "\n"); strings.TrimSpace(s) != "" {
		return adapterkit.CapText([]byte(s))
	}
	return adapterkit.CapText([]byte(text))
}
