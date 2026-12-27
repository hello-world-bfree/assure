package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/hello-world-bfree/assure/internal/adapterkit"
	"github.com/hello-world-bfree/assure/internal/adapterproto"
)

// Must fit, for the last target, in the 60 seconds assure allows after the budget.
const replayTimeout = 20 * time.Second

func fuzzAll(ctx context.Context, ca adapterkit.CampaignArgs, ready []tsTarget, deadline time.Time, out *adapterproto.Campaign) {
	shares := adapterkit.NewShares(ready, func(t tsTarget) bool { return ca.Scope.Beside(t.path) }, deadline, ca.Seed, time.Now)
	shares.First = tsTarget.isScan
	for ctx.Err() == nil {
		t, share, ok := shares.Next()
		if !ok {
			break
		}
		if t.isScan() {
			rep, measured := t.scanTarget(ctx, share)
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

// fuzz runs rounds until the share ends or one fails. Rounds do not grow, because only project code
// can set how many inputs fast-check tries.
func (t tsTarget) fuzz(ctx context.Context, ca adapterkit.CampaignArgs, share time.Duration) (adapterproto.CampaignTarget, *adapterproto.Crasher) {
	start := time.Now()
	round, cancel := context.WithDeadline(ctx, start.Add(share))
	defer cancel()
	rep := t.report("ran", "")
	var crash *adapterproto.Crasher
	reason := "one run takes longer than its share of the budget"
	for crash == nil {
		seed := roundSeed(ca.Seed, t, rep.Runs)
		run, err := t.u.vitest(round, seed, t.file(), "--coverage.enabled=false")
		if round.Err() != nil {
			break
		}
		var failed *tsFailure
		if err == nil {
			failed, err = t.roundVerdict(run)
		}
		if err != nil {
			reason = err.Error()
			break
		}
		rep.Runs++
		if failed != nil {
			rep.Seconds = time.Since(start).Seconds()
			crash = t.crasher(ctx, ca, seed, *failed)
		}
	}
	if crash == nil {
		rep.Seconds = time.Since(start).Seconds()
	}
	if rep.Runs == 0 {
		rep.Status, rep.Reason = "not-run", reason
	}
	return rep, crash
}

// roundVerdict counts a failure outside the tests, such as a hook's, as one the inputs caused: the file
// passed with its fixed seed.
func (t tsTarget) roundVerdict(run vitestRun) (*tsFailure, error) {
	failed, err := t.verdict(run)
	if outside, ok := errors.AsType[outsideError](err); ok {
		return &tsFailure{text: outside.text}, nil
	}
	return failed, err
}

// roundSeed stays in the range that fast-check prints back unchanged.
func roundSeed(campaign uint64, t tsTarget, run int) string {
	return strconv.FormatUint(adapterkit.RunSeed(campaign, t.path, t.name(), run)&maxSeed, 10)
}

var (
	printedSeed           = regexp.MustCompile(`\{ seed: (-?\d+)`)
	printedCounterexample = regexp.MustCompile(`(?s)Counterexample: .*?\nShrunk \d+ time\(s\)`)
	stackFrame            = regexp.MustCompile(`(?m)^\s+at .*\n?`)
	// @fast-check/vitest puts the seed in the test's name.
	seedInName = regexp.MustCompile(` \(with seed=-?\d+\)$`)
)

// crasher replays a failure once in the copy and writes the command that reproduces it from the
// manifest root.
func (t tsTarget) crasher(ctx context.Context, ca adapterkit.CampaignArgs, seed string, f tsFailure) *adapterproto.Crasher {
	c := &adapterproto.Crasher{Target: t.name(), Path: t.path, Counterexample: t.counterexample(f), Seed: seed, Reproduce: t.command(seed, f.test)}
	replay, cancel := context.WithTimeout(ctx, replayTimeout)
	defer cancel()
	args := []string{"--coverage.enabled=false"}
	if f.test != "" {
		args = append(args, "-t", testPattern(f.test))
	}
	run, err := t.u.vitest(replay, seed, t.file(), args...)
	var again *tsFailure
	if err == nil {
		again, err = t.roundVerdict(run)
	}
	var notes []string
	switch {
	case replay.Err() != nil:
		notes = append(notes, "The replay did not finish within "+replayTimeout.String()+".")
	case err != nil:
		notes = append(notes, "The replay did not run: "+err.Error())
	case again == nil:
		notes = append(notes, "The test passed when it was replayed with the same seed.")
	case t.counterexample(*again) != c.Counterexample:
		notes = append(notes, "The replay failed on another counterexample: "+t.counterexample(*again))
	default:
		c.Reproduced = true
	}
	if m := printedSeed.FindStringSubmatch(f.text); m != nil && m[1] != seed {
		notes = append(notes, fmt.Sprintf("fast-check used seed %s, not the ASSURE_SEED it was given, so the command may draw other inputs. The unit's vitest setup file must read ASSURE_SEED and configure the copy of fast-check the test uses; `assure reference typescript` shows how.", m[1]))
	}
	if file, err := saveCrasher(ca.Crashers, c); err != nil {
		notes = append(notes, "The crasher could not be saved: "+err.Error())
	} else {
		c.File = file
	}
	c.Note = strings.Join(notes, " ")
	return c
}

// saveCrasher keeps the seed past the next campaign, which replaces the findings file. fast-check itself
// writes nothing that could be saved.
func saveCrasher(dir string, c *adapterproto.Crasher) (string, error) {
	data := []byte(c.Reproduce + "\n\n" + c.Counterexample + "\n")
	file := path.Join(adapterkit.CrasherDir(c.Path, c.Target, data), "crasher.txt")
	dst := filepath.Join(dir, filepath.FromSlash(file))
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return "", err
	}
	return file, os.WriteFile(dst, data, 0o644)
}

// counterexample leaves out what differs between two reports of one failure, such as the seed and the
// copy's path, because the finding's ID hashes this text.
func (t tsTarget) counterexample(f tsFailure) string {
	text := f.text
	if m := printedCounterexample.FindString(text); m != "" {
		text = m[:strings.LastIndex(m, "\n")]
	} else {
		text = t.u.withoutCopy(stackFrame.ReplaceAllString(text, ""))
	}
	f.test, f.text = seedInName.ReplaceAllString(f.test, ""), strings.TrimSpace(text)
	return adapterkit.CapText([]byte(f.String()))
}

func testPattern(name string) string {
	if short := seedInName.ReplaceAllString(name, ""); short != name {
		return "^" + regexp.QuoteMeta(short) + ` \(with seed=`
	}
	return "^" + regexp.QuoteMeta(name) + "$"
}

// command reruns the test in the work tree. The time limit is off as in the campaign, because
// shrinking can take longer than vitest's default.
func (t tsTarget) command(seed, test string) string {
	u := t.u
	cmd := "ASSURE_SEED=" + seed + " " + adapterkit.ShellQuote(adapterkit.RelSlash(u.orig, u.bin())) + " run --testTimeout=0 " +
		adapterkit.ShellQuote(adapterkit.RelSlash(u.orig, filepath.Join(u.c.root, filepath.FromSlash(t.path))))
	if test != "" {
		cmd += " -t " + adapterkit.ShellQuote(testPattern(test))
	}
	if u.orig != u.c.root {
		cmd = "(cd " + adapterkit.ShellQuote(adapterkit.RelSlash(u.c.root, u.orig)) + " && " + cmd + ")"
	}
	return cmd
}
