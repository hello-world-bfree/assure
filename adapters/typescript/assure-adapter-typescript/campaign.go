package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/hello-world-bfree/assure/internal/adapterkit"
	"github.com/hello-world-bfree/assure/internal/adapterproto"
)

// campaignTools are the ones a campaign cannot run without.
var campaignTools = []string{"fast-check", "vitest"}

//go:embed campaign_reporter.mjs
var campaignReporter []byte

// campaignUnit is one unit's copy and the commands run in it.
type campaignUnit struct {
	c        runContext
	orig     string // the unit in the work tree
	dir      string // holds the copy and everything the runs write
	root     string // the manifest root's counterpart in the copy
	tree     string // the git top-level's counterpart in the copy
	unit     string // the unit's counterpart in the copy
	seed     string // the fixed seed
	env      []string
	coverage bool // @vitest/coverage-v8 is installed
	logs     int
}

func runCampaign(ctx context.Context, ca adapterkit.CampaignArgs, tmp string, deadline time.Time) (adapterproto.Campaign, error) {
	out := adapterkit.EmptyCampaign()
	c, resp, env, err := newRunContext(adapterkit.RunArgs{Scope: ca.Scope, Out: ca.Out}, campaignTools)
	if err != nil {
		return out, err
	}
	if env != "" {
		out.Environment = &adapterproto.Environment{Message: env}
		return out, nil
	}
	out.ToolVersions, out.PinnedBy, out.Untracked = resp.ToolVersions, resp.PinnedBy, resp.Untracked
	budget, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	var units []unitTargets
	for i, name := range slices.Sorted(maps.Keys(c.sel)) {
		sources, err := changedSources(c, name)
		if err != nil {
			return out, err
		}
		if len(sources) == 0 {
			continue
		}
		u, msg, err := c.campaignUnit(name, filepath.Join(realPath(tmp), strconv.Itoa(i)), &out)
		if err != nil {
			return out, err
		}
		if msg != "" {
			empty := adapterkit.EmptyCampaign()
			empty.Environment = &adapterproto.Environment{Message: msg}
			return empty, nil
		}
		found, settled, err := u.discover(budget, ca, sources)
		if err != nil {
			return out, err
		}
		units = append(units, unitTargets{found, settled})
	}
	ready, settled := mergeUnits(units)
	out.Targets = append(out.Targets, settled...)
	fuzzAll(ctx, ca, ready, deadline, &out)
	return out, nil
}

type unitTargets struct {
	ready   []tsTarget
	settled []adapterproto.CampaignTarget
}

// mergeUnits reports each file once, though a unit that holds another can list the inner one's test
// files too. The innermost unit that could run the file wins, because a test runs best with the config
// of its own unit. units is sorted by directory, so an inner one follows the one that holds it.
func mergeUnits(units []unitTargets) (ready []tsTarget, settled []adapterproto.CampaignTarget) {
	seen := map[string]bool{}
	first := func(path string) bool {
		old := seen[path]
		seen[path] = true
		return !old
	}
	for _, u := range slices.Backward(units) {
		for _, t := range u.ready {
			if first(t.path) {
				ready = append(ready, t)
			}
		}
		for _, t := range u.settled {
			if t.Status == "failing" && first(t.Path) {
				settled = append(settled, t)
			}
		}
	}
	for _, u := range slices.Backward(units) {
		for _, t := range u.settled {
			if t.Status != "failing" && first(t.Path) {
				settled = append(settled, t)
			}
		}
	}
	return ready, settled
}

// campaignUnit copies a unit and records whether it has the coverage tool. Without it, targets are
// found by name.
func (c runContext) campaignUnit(unit, dir string, out *adapterproto.Campaign) (*campaignUnit, string, error) {
	tree := filepath.Join(dir, "tree")
	u := &campaignUnit{
		c: c, orig: unit, dir: dir, tree: tree,
		root: filepath.Join(tree, filepath.FromSlash(adapterkit.RelSlash(c.top, c.root))),
		unit: filepath.Join(tree, filepath.FromSlash(adapterkit.RelSlash(c.top, unit))),
	}
	temp := u.temp()
	u.env = []string{"TMPDIR=" + temp, "TMP=" + temp, "TEMP=" + temp, "NO_COLOR=1", "FORCE_COLOR=0"}
	if msg, err := u.coverageTool(out); err != nil || msg != "" {
		return nil, msg, err
	}
	var err error
	if u.seed, err = assureSeed(c.root); err != nil {
		return nil, "", err
	}
	if err := os.MkdirAll(temp, 0o755); err != nil {
		return nil, "", err
	}
	if err := os.WriteFile(u.reporter(), campaignReporter, 0o644); err != nil {
		return nil, "", err
	}
	if err := adapterkit.WorkTree(c.top, unit, tree); err != nil {
		return nil, "", err
	}
	return u, "", linkModules(c.top, tree)
}

func (u *campaignUnit) coverageTool(out *adapterproto.Campaign) (string, error) {
	lock, err := findLockfile(u.c.top, u.orig)
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(tsTools, func(t tsTool) bool { return t.name == "@vitest/coverage-v8" })
	r, res, problem := resolveTool(u.c.top, u.orig, lock, tsTools[i])
	switch res {
	case toolFailed:
		return problem, nil
	case toolResolved:
		u.coverage = true
		record(out.ToolVersions, r.name, r.version)
		record(out.PinnedBy, r.name, r.pinnedBy)
		if r.untracked && !slices.Contains(out.Untracked, r.name) {
			out.Untracked = append(out.Untracked, r.name)
		}
	}
	return "", nil
}

func (u *campaignUnit) bin() string      { return u.c.tools[u.orig]["vitest"].bin }
func (u *campaignUnit) reporter() string { return filepath.Join(u.dir, "campaign_reporter.mjs") }
func (u *campaignUnit) temp() string     { return filepath.Join(u.dir, "t") }

// vitestRun is one finished vitest process.
type vitestRun struct {
	adapterkit.ExecResult
	report *vitestReport // nil when vitest wrote none
	errors campaignErrors
}

// campaignErrors is what the reporter writes.
type campaignErrors struct {
	Hooks     []string `json:"hooks"`     // of describe blocks
	Unhandled []string `json:"unhandled"` // those that belong to no test
}

// vitest runs one test file of the copy.
func (u *campaignUnit) vitest(ctx context.Context, seed, file string, args ...string) (vitestRun, error) {
	return u.vitestEnv(ctx, nil, seed, file, args...)
}

func (u *campaignUnit) vitestEnv(ctx context.Context, env []string, seed, file string, args ...string) (vitestRun, error) {
	u.logs++
	base := filepath.Join(u.dir, "vitest-"+strconv.Itoa(u.logs))
	args = append(append([]string{"run"}, args...), "--testTimeout=0", "--hookTimeout=0", "--retry=0",
		"--reporter=json", "--reporter="+u.reporter(), "--outputFile="+base+".json", file)
	env = append([]string{"ASSURE_SEED=" + seed, "ASSURE_CAMPAIGN_ERRORS=" + base + ".errors", "ASSURE_CAMPAIGN_FILE=" + file}, env...)
	res, err := u.exec(ctx, base, env, args...)
	run := vitestRun{ExecResult: res}
	if err != nil {
		return run, err
	}
	if r, err := readVitestReport(base + ".json"); err == nil {
		run.report = &r
	}
	data, err := os.ReadFile(base + ".errors")
	if errors.Is(err, fs.ErrNotExist) {
		return run, nil
	}
	if err == nil {
		err = json.Unmarshal(data, &run.errors)
	}
	return run, err
}

func (u *campaignUnit) exec(ctx context.Context, base string, env []string, args ...string) (adapterkit.ExecResult, error) {
	cmd := exec.CommandContext(ctx, u.bin(), args...)
	cmd.Dir = u.unit
	cmd.Env = append(append(cmd.Environ(), u.env...), env...)
	cmd.Cancel = func() error { return killTree(cmd.Process) }
	res, err := adapterkit.RunLogged(ctx, cmd, base+".log")
	if ctx.Err() != nil {
		return res, ctx.Err()
	}
	return res, err
}

// exited describes a vitest run that ended without the result it was run for.
func (u *campaignUnit) exited(res adapterkit.ExecResult) error {
	output := adapterkit.CapText([]byte(u.withoutCopy(string(res.Output))))
	if res.Code == -1 {
		return errors.New("a signal ended vitest: " + output)
	}
	return fmt.Errorf("vitest exited %d: %s", res.Code, output)
}
