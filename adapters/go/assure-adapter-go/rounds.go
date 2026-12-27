package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"time"

	"github.com/hello-world-bfree/assure/internal/adapterkit"
	"github.com/hello-world-bfree/assure/internal/adapterproto"
)

const (
	skipsItself   = "the test skips itself"
	defaultChecks = 100
	// rapid gives up on a property after ten times this many invalid draws, so leave it room.
	maxChecks = 1 << 27
	// The three below, for the last target, must fit in the 60 seconds assure allows after the budget.
	fuzzMinimize  = 10 * time.Second
	fuzzStop      = 5 * time.Second
	replayTimeout = 20 * time.Second
)

// tempEnv puts the temporary files of go and the tests where the campaign deletes them, since a
// killed process does not delete its own.
func (r *campaignRun) tempEnv() []string {
	dir := filepath.Join(r.tmp, "t")
	return []string{"TMPDIR=" + dir, "TMP=" + dir, "TEMP=" + dir, "GOTMPDIR=" + dir}
}

func (r *campaignRun) exec(ctx context.Context, bin, dir string, env []string, args ...string) (adapterkit.ExecResult, error) {
	cmd := exec.CommandContext(ctx, bin, append([]string{"-test.paniconexit0"}, args...)...)
	cmd.Dir = filepath.Join(r.root, filepath.FromSlash(dir))
	cmd.Env = append(append(cmd.Environ(), r.tempEnv()...), env...)
	r.mu.Lock()
	r.bins++
	log := filepath.Join(r.tmp, "bin", strconv.Itoa(r.bins)+".log")
	r.mu.Unlock()
	return adapterkit.RunLogged(ctx, cmd, log)
}

// readyTarget is a target whose test binary is built, so that compiling does not use up its share.
type readyTarget struct {
	goTarget
	mod, bin string
}

func (r *campaignRun) fuzzAll(ctx, budget context.Context, targets []goTarget, deadline time.Time, c *adapterproto.Campaign) {
	ready, unbuilt := r.buildAll(budget, targets)
	c.Targets = append(c.Targets, unbuilt...)
	shares := adapterkit.NewShares(ready, func(t readyTarget) bool { return r.args.Scope.Beside(t.path) }, deadline, r.args.Seed, time.Now)
	shares.First = func(t readyTarget) bool { return t.isScan() }
	for ctx.Err() == nil {
		t, share, ok := shares.Next()
		if !ok {
			break
		}
		if t.isScan() {
			rep, measured := r.scanTarget(ctx, t, share)
			c.Targets, c.Measurements = append(c.Targets, rep), append(c.Measurements, measured...)
			continue
		}
		rep, crash := r.fuzzTarget(ctx, t, share)
		c.Targets = append(c.Targets, rep)
		if crash != nil {
			c.Crashers = append(c.Crashers, *crash)
		}
	}
	for _, t := range shares.Dropped() {
		c.Targets = append(c.Targets, t.report("not-run", fmt.Sprintf("the budget left less than %s for each target", adapterkit.MinShare)))
	}
}

func (r *campaignRun) buildAll(ctx context.Context, targets []goTarget) (ready []readyTarget, unbuilt []adapterproto.CampaignTarget) {
	type key struct {
		dir  string
		fuzz bool
	}
	type built struct{ mod, bin, reason string }
	bins := map[key]built{}
	scans := map[string][]goTarget{}
	for _, t := range targets {
		if t.isScan() {
			scans[t.dir()] = append(scans[t.dir()], t)
		}
	}
	for _, t := range targets {
		k := key{t.dir(), t.isFuzz()}
		b, ok := bins[k]
		if !ok {
			// A cached coverage map skips discovery, which would have written the drivers.
			if err := r.writeDrivers(scans[t.dir()]); err != nil {
				b.reason = "generating its sensitivity driver: " + err.Error()
			} else {
				b = r.buildTarget(ctx, t)
			}
			bins[k] = b
		}
		if b.reason != "" {
			unbuilt = append(unbuilt, t.report("not-run", b.reason))
			continue
		}
		ready = append(ready, readyTarget{goTarget: t, mod: b.mod, bin: b.bin})
	}
	return ready, unbuilt
}

func (r *campaignRun) buildTarget(ctx context.Context, t goTarget) (b struct{ mod, bin, reason string }) {
	mod, ok := moduleOf(r.root, t.dir())
	if !ok {
		b.reason = "no go.mod above " + t.path
		return b
	}
	var flags []string
	if t.isFuzz() {
		// Without -fuzz, the binary has no coverage counters to guide the fuzzer.
		flags = []string{"-fuzz=."}
	}
	bin, msg, err := r.build(ctx, mod, t.dir(), flags...)
	switch {
	case ctx.Err() != nil:
		b.reason = "target discovery and building used the whole budget"
	case err != nil:
		b.reason = "building its test binary: " + err.Error()
	case msg != "":
		b.reason = "its test binary does not build: " + msg
	}
	b.mod, b.bin = mod, bin
	return b
}

// outcome is what one target's share produced. runs counts completed processes, the failing one
// included.
type outcome struct {
	runs    int
	inputs  *int64
	reason  string
	failure *failure
}

type failure struct {
	output []byte
	seed   string // set when a seed, not a file, picks the inputs
	checks int
	file   string // in the copy; "" when the tool saved nothing
}

func (r *campaignRun) fuzzTarget(ctx context.Context, t readyTarget, share time.Duration) (adapterproto.CampaignTarget, *adapterproto.Crasher) {
	start := time.Now()
	var o outcome
	var err error
	if t.isFuzz() {
		o, err = r.fuzzNative(ctx, t, share)
	} else {
		o, err = r.fuzzRapid(ctx, t, start.Add(share))
	}
	rep := t.report("ran", "")
	rep.Seconds = time.Since(start).Seconds()
	switch {
	case err != nil:
		rep.Status, rep.Reason = "not-run", err.Error()
	case o.runs == 0:
		rep.Status, rep.Reason = "not-run", o.reason
	default:
		rep.Runs, rep.Inputs = o.runs, o.inputs
	}
	if rep.Status != "ran" || o.failure == nil {
		return rep, nil
	}
	return rep, r.crasher(ctx, t, *o.failure)
}

var execsLine = regexp.MustCompile(`(?m)^fuzz: elapsed: .*\bexecs: (\d+)`)

func (r *campaignRun) fuzzNative(ctx context.Context, t readyTarget, share time.Duration) (outcome, error) {
	corpus := path.Join("testdata", "fuzz", t.name)
	before, err := r.files(t.dir(), corpus)
	if err != nil {
		return outcome{}, err
	}
	run, cancel := context.WithTimeout(ctx, share+fuzzMinimize+fuzzStop)
	defer cancel()
	res, err := r.exec(run, t.bin, t.dir(), nil, "-test.v", "-test.run=^$", "-test.fuzz="+t.run(), "-test.fuzztime="+share.String(),
		"-test.fuzzminimizetime="+fuzzMinimize.String(), "-test.fuzzcachedir="+r.fuzzCache(t))
	if err != nil {
		return outcome{}, err
	}
	o := outcome{runs: 1}
	if m := execsLine.FindAllSubmatch(res.Output, -1); len(m) > 0 {
		if n, err := strconv.ParseInt(string(m[len(m)-1][1]), 10, 64); err == nil {
			o.inputs = &n
		}
	}
	switch {
	case run.Err() != nil:
		return outcome{reason: fmt.Sprintf("the fuzzer did not stop within %s of its share's end", fuzzMinimize+fuzzStop)}, nil
	case res.Code == 0:
		if skippedTest.Match(res.Output) {
			return outcome{reason: skipsItself}, nil
		}
		if o.inputs == nil || *o.inputs == 0 {
			return outcome{reason: "its share ended before the fuzzer tried an input"}, nil
		}
		return o, nil
	}
	file, err := r.newFile(t.dir(), corpus, before)
	o.failure = &failure{output: res.Output, file: file}
	return o, err
}

// fuzzCache is the directory go test -fuzz keeps its generated corpus in, so that campaigns and the
// user's own fuzzing build on each other's inputs.
func (r *campaignRun) fuzzCache(t readyTarget) string {
	modDir := filepath.Join(r.root, filepath.FromSlash(t.mod))
	cache, err := adapterkit.ToolOutput(modDir, "go", "env", "GOCACHE")
	if err == nil {
		if pkg, err := adapterkit.ToolOutput(modDir, "go", "list", "./"+inModule(t.mod, t.dir())); err == nil {
			return filepath.Join(cache, "fuzz", filepath.FromSlash(pkg))
		}
	}
	return filepath.Join(r.tmp, "fuzzcache")
}

var (
	rapidCount  = regexp.MustCompile(`\[rapid\] (?:OK, passed|failed after|panic after) (\d+) tests`)
	skippedTest = regexp.MustCompile(`(?m)^--- SKIP: `)
)

func (r *campaignRun) fuzzRapid(ctx context.Context, t readyTarget, end time.Time) (outcome, error) {
	const corpus = "testdata/rapid"
	o := outcome{reason: "one run takes longer than its share of the budget", inputs: new(int64)}
	run, cancel := context.WithDeadline(ctx, end)
	defer cancel()
	before, err := r.files(t.dir(), corpus)
	if err != nil {
		return o, err
	}
	for n, checks := 0, defaultChecks; run.Err() == nil; n++ {
		seed := strconv.FormatUint(max(adapterkit.RunSeed(r.args.Seed, t.path, t.name, n), 1), 10)
		start := time.Now()
		// A round aims to use a quarter of the time left. Shrinking gets another quarter, so a failure
		// is not lost to the deadline.
		shrink := min(time.Until(end)/4, 10*time.Second)
		res, err := r.exec(run, t.bin, t.dir(), nil, "-test.v", "-test.run="+t.run(), "-rapid.seed="+seed,
			"-rapid.checks="+strconv.Itoa(checks), "-rapid.shrinktime="+shrink.String())
		if run.Err() != nil {
			break
		}
		if err != nil {
			return o, err
		}
		if res.Code == 0 && skippedTest.Match(res.Output) {
			return outcome{reason: skipsItself}, nil
		}
		o.runs++
		for _, m := range rapidCount.FindAllSubmatch(res.Output, -1) {
			if n, err := strconv.ParseInt(string(m[1]), 10, 64); err == nil {
				*o.inputs += n
			}
		}
		if res.Code != 0 {
			file, err := r.newFile(t.dir(), corpus, before)
			o.failure = &failure{output: res.Output, seed: seed, checks: checks, file: file}
			return o, err
		}
		checks = nextChecks(checks, time.Since(start), time.Until(end))
	}
	return o, nil
}

func nextChecks(checks int, took, left time.Duration) int {
	return adapterkit.NextRound(checks, maxChecks, took, left)
}

func (r *campaignRun) files(dir, sub string) (map[string]bool, error) {
	base := filepath.Join(r.root, filepath.FromSlash(dir), filepath.FromSlash(sub))
	out := map[string]bool{}
	err := filepath.WalkDir(base, func(p string, e fs.DirEntry, err error) error {
		if err == nil && e.Type().IsRegular() {
			out[p] = true
		}
		return err
	})
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	return out, err
}

func (r *campaignRun) newFile(dir, sub string, before map[string]bool) (string, error) {
	after, err := r.files(dir, sub)
	if err != nil {
		return "", err
	}
	found := ""
	for p := range after {
		if !before[p] && (found == "" || p < found) {
			found = p
		}
	}
	return found, nil
}
