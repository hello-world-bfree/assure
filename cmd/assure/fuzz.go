package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/hello-world-bfree/assure/internal/adapterproto"
	"github.com/hello-world-bfree/assure/internal/app"
	"github.com/hello-world-bfree/assure/internal/core"
)

const (
	fuzzUsage     = "usage: assure fuzz [<path | glob | file:start-end>... | --changed-from <ref> | --merge-base-with <ref>] [--budget <duration>]"
	defaultBudget = 5 * time.Minute
)

type fuzzArgs struct {
	scope     []string
	ref       string
	mergeWith string
	budget    time.Duration
}

// errReported marks an error the flag package has already printed.
var errReported = errors.New("already reported")

func parseFuzz(args []string, stderr io.Writer) (fuzzArgs, error) {
	var fa fuzzArgs
	fs := flag.NewFlagSet("fuzz", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&fa.ref, "changed-from", "", "git ref whose diff to the working tree, plus untracked files, is the scope (default HEAD)")
	fs.StringVar(&fa.mergeWith, "merge-base-with", "", "git ref whose merge base with HEAD is the changed-from point")
	fs.DurationVar(&fa.budget, "budget", defaultBudget, "time to spend generating inputs, including finding the targets")
	// The flag package stops at the first scope argument, and `assure fuzz <path> --budget 2m` is
	// the natural order.
	for rest := args; ; {
		if err := fs.Parse(rest); err != nil {
			return fa, errReported
		}
		parsed := len(rest) - fs.NArg()
		if fs.NArg() == 0 {
			break
		}
		if parsed > 0 && rest[parsed-1] == "--" {
			fa.scope = append(fa.scope, fs.Args()...)
			break
		}
		fa.scope = append(fa.scope, fs.Arg(0))
		rest = fs.Args()[1:]
	}
	refs := 0
	var empty error
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "budget" {
			return
		}
		refs++
		if f.Value.String() == "" {
			empty = fmt.Errorf("--%s needs a git ref", f.Name)
		}
	})
	switch {
	case empty != nil:
		return fa, empty
	case refs > 1:
		return fa, errors.New("--changed-from and --merge-base-with cannot be combined")
	case refs > 0 && len(fa.scope) > 0:
		return fa, errors.New("a scope argument cannot be combined with --changed-from or --merge-base-with")
	case fa.budget <= 0:
		return fa, fmt.Errorf("--budget %s is not a positive duration", fa.budget)
	}
	return fa, nil
}

// resolve returns the scope and the arguments that name it, which the findings record.
func (fa fuzzArgs) resolve(m *core.Manifest) ([]app.ScopeFile, []string, error) {
	if len(fa.scope) > 0 {
		wd, err := os.Getwd()
		if err != nil {
			return nil, nil, err
		}
		scope, err := app.ResolveScope(m, wd, fa.scope)
		return scope, fa.scope, err
	}
	if fa.mergeWith != "" {
		base, err := app.MergeBase(m.RepoRoot, fa.mergeWith)
		if err != nil {
			return nil, nil, &app.UsageError{Arg: "--merge-base-with", Reason: err.Error()}
		}
		scope, err := app.ChangedScope(m, base)
		return scope, []string{"--merge-base-with", fa.mergeWith}, err
	}
	ref := fa.ref
	if ref == "" {
		ref = "HEAD"
	}
	scope, err := app.ChangedScope(m, ref)
	return scope, []string{"--changed-from", ref}, err
}

func runFuzz(args []string, stdout, stderr io.Writer) int {
	start := time.Now()
	fail := func(code int, err error) int {
		_, _ = fmt.Fprintf(stderr, "assure: %v\n", err)
		return code
	}
	fa, err := parseFuzz(args, stderr)
	if err != nil {
		if !errors.Is(err, errReported) {
			_, _ = fmt.Fprintf(stderr, "assure: %v\n", err)
		}
		_, _ = fmt.Fprintln(stderr, fuzzUsage)
		return 2
	}
	m := cwdManifest(stderr)
	if m == nil {
		return 2
	}
	printWarnings(stderr, m)
	expected, err := core.LoadExpectedSensitivity(m.ConfigDir)
	if err != nil {
		return fail(2, err)
	}
	scope, named, err := fa.resolve(m)
	if _, ok := errors.AsType[*app.UsageError](err); ok {
		return fail(2, err)
	}
	if err != nil {
		return fail(1, err)
	}
	if len(scope) == 0 {
		if _, err := fmt.Fprintf(stdout, "fuzz: nothing to fuzz: no source or test line changed (%s)\n", strings.Join(named, " ")); err != nil {
			return fail(1, err)
		}
		return 0
	}
	ctx, stop := signal.NotifyContext(context.Background(), stopSignals()...)
	defer stop()
	res, err := app.Fuzz(ctx, m, app.FuzzRequest{
		Args: named, Scope: scope, Budget: fa.budget, Start: start, Expected: expected,
		Started: func(lang string, share time.Duration) {
			_, _ = fmt.Fprintf(stderr, "assure: fuzzing %s for %s\n", lang, share.Round(time.Second/10))
		},
	})
	if err != nil {
		return fail(1, err)
	}
	saved, err := app.SavedCrashers(m.StateDir)
	if err != nil {
		return fail(1, err)
	}
	out, unfuzzed := fuzzSummary(res, saved, m.StateDir)
	if _, err := io.WriteString(stdout, out); err != nil {
		return fail(1, err)
	}
	for _, line := range unfuzzed {
		_, _ = fmt.Fprintf(stderr, "assure: %s\n", line)
	}
	if len(unfuzzed) > 0 {
		return 1
	}
	return 0
}

// stopSignals includes SIGHUP because an adapter runs in its own process group, which a closing
// terminal does not signal. Under nohup SIGHUP is ignored, and listening for it would undo that.
func stopSignals() []os.Signal {
	sigs := []os.Signal{os.Interrupt, syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) {
		sigs = append(sigs, syscall.SIGHUP)
	}
	return sigs
}

func fuzzSummary(res app.FuzzResult, saved int, stateDir string) (out string, unfuzzed []string) {
	var b strings.Builder
	for _, fl := range res.Languages {
		if fl.Reason != "" {
			line := "fuzz: " + fl.Lang + " not fuzzed: " + oneLine(fl.Reason)
			unfuzzed = append(unfuzzed, line)
			continue
		}
		crashed := map[[2]string]bool{}
		for _, c := range fl.Crashers {
			crashed[[2]string{c.Path, c.Target}] = true
		}
		inTargets := 0.0
		for _, t := range fl.Targets {
			inTargets += t.Seconds
			fmt.Fprintf(&b, "%s\t%s\t%s\t%s\n", fl.Lang, printablePath(t.Path), oneLine(t.Name), targetResult(t, crashed[[2]string{t.Path, t.Name}]))
		}
		if len(fl.Targets) == 0 {
			fmt.Fprintf(&b, "fuzz: no %s fuzz, property, or sensitivity target covers the scope\n", fl.Lang)
		}
		fmt.Fprintf(&b, "fuzz: %s spent %.1fs finding targets and %.1fs running them\n", fl.Lang, max(fl.Elapsed.Seconds()-inTargets, 0), inTargets)
	}
	for _, line := range unfuzzed {
		b.WriteString(line + "\n")
	}
	for _, e := range res.Stale {
		fmt.Fprintf(&b, "fuzz: an entry in %s matches nothing: %s\n", core.ExpectedSensitivityFile, oneLine(app.DescribeExpected(e)))
	}
	if saved > 0 {
		noun := "crashers"
		if saved == 1 {
			noun = "crasher"
		}
		fmt.Fprintf(&b, "fuzz: %d saved %s, from this and earlier campaigns, in %s\n", saved, noun, app.FuzzCrashersDir(stateDir))
	}
	b.WriteString(countLine("fuzz", res.Findings, app.FuzzFindingsPath(stateDir)) + "\n")
	return b.String(), unfuzzed
}

func targetResult(t adapterproto.CampaignTarget, crashed bool) string {
	if t.Reason != "" {
		return t.Status + "\t" + oneLine(t.Reason)
	}
	status := t.Status
	if crashed {
		status = "crashed"
	}
	work := fmt.Sprintf("%d runs", t.Runs)
	if t.Runs == 1 {
		work = "1 run"
	}
	if t.Kind == adapterproto.SensitivityTarget {
		work = fmt.Sprintf("%d of %d steps", t.StepsRun, t.StepsDeclared)
	}
	if t.Inputs != nil {
		work += fmt.Sprintf(", %d inputs", *t.Inputs)
	}
	return fmt.Sprintf("%s\t%s in %.1fs", status, work, t.Seconds)
}

// printablePath quotes a path that would break the tab-separated line, and prints others as they are.
func printablePath(p string) string {
	if strings.ContainsFunc(p, unicode.IsControl) {
		return strconv.Quote(p)
	}
	return p
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
