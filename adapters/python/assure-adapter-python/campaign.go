package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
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
var campaignTools = []string{"pytest", "pytest-randomly", "hypothesis"}

//go:embed campaign_plugin.py
var campaignPlugin []byte

const pluginModule = "assure_campaign_plugin"

// campaignUnit is one unit's copy and the commands run in it.
type campaignUnit struct {
	c    runContext
	orig string // the unit in the work tree; unit is its copy
	mutationTree
	root     string // the manifest root's counterpart in the copy
	coverage bool   // coverage and pytest-cov are installed
	noCov    bool   // pytest-cov is installed, and the project's options may turn it on
	logs     int
}

func runCampaign(ctx context.Context, ca adapterkit.CampaignArgs, tmp string, deadline time.Time) (adapterproto.Campaign, error) {
	out := adapterkit.EmptyCampaign()
	c, resp, env, err := newRunContext(adapterkit.RunArgs{Scope: ca.Scope, Out: ca.Out}, campaignTools)
	if err != nil {
		return out, err
	}
	// Tests and reproduce commands run in other directories.
	if ca.Crashers, err = filepath.Abs(ca.Crashers); err != nil {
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
	ready   []pyTarget
	settled []adapterproto.CampaignTarget
}

// mergeUnits reports each target once, though a unit that holds another also finds the inner one's
// targets. The innermost unit that could run a target wins, because it runs best in its own environment.
// units is sorted by directory, so an inner one follows the one that holds it.
func mergeUnits(units []unitTargets) (ready []pyTarget, settled []adapterproto.CampaignTarget) {
	seen, collected := map[targetKey]bool{}, map[string]bool{}
	first := func(path, name string) bool {
		k := targetKey{path, name}
		old := seen[k]
		seen[k] = true
		collected[path] = collected[path] || name != collectionCase
		return !old
	}
	for _, u := range slices.Backward(units) {
		for _, t := range u.ready {
			if first(t.path, t.name) {
				ready = append(ready, t)
			}
		}
		for _, t := range u.settled {
			if t.Status == "failing" && first(t.Path, t.Name) {
				settled = append(settled, t)
			}
		}
	}
	for _, u := range slices.Backward(units) {
		for _, t := range u.settled {
			// An outer unit may be unable to collect a file whose targets an inner one found.
			if t.Name == collectionCase && collected[t.Path] {
				continue
			}
			if t.Status != "failing" && first(t.Path, t.Name) {
				settled = append(settled, t)
			}
		}
	}
	return ready, settled
}

// campaignUnit copies a unit and records the coverage tools it has. Without them, targets are found
// by name.
func (c runContext) campaignUnit(unit, dir string, out *adapterproto.Campaign) (*campaignUnit, string, error) {
	u := &campaignUnit{c: c, orig: unit, coverage: true}
	if msg, err := u.coverageTools(out); err != nil || msg != "" {
		return nil, msg, err
	}
	plugins := filepath.Join(dir, "plugins")
	for _, d := range []string{plugins, filepath.Join(dir, "t")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, "", err
		}
	}
	if err := os.WriteFile(filepath.Join(plugins, pluginModule+".py"), campaignPlugin, 0o644); err != nil {
		return nil, "", err
	}
	t, msg, err := c.mutationTree(unit, dir)
	if err != nil || msg != "" {
		return nil, msg, err
	}
	u.mutationTree = t
	temp := u.temp()
	u.root = filepath.Join(t.tree, filepath.FromSlash(adapterkit.RelSlash(c.top, c.root)))
	// Unlike a mutant, the copy never changes, so every round can reuse the first one's bytecode.
	u.env = append(u.env, treeEnv(u.unit)[0]+string(os.PathListSeparator)+plugins, "PYTHONDONTWRITEBYTECODE=",
		"TMPDIR="+temp, "TMP="+temp, "TEMP="+temp, "HYPOTHESIS_STORAGE_DIRECTORY="+filepath.Join(dir, "hypothesis"))
	return u, "", nil
}

func (u *campaignUnit) coverageTools(out *adapterproto.Campaign) (string, error) {
	env := u.c.units[u.orig].environment
	site, err := sitePackages(env.venv)
	if err != nil {
		return "", err
	}
	for _, t := range pyTools {
		if t.name != "coverage" && t.name != "pytest-cov" {
			continue
		}
		r, res, problem := resolveTool(u.c.top, env.lock, site, t)
		switch res {
		case toolFailed:
			return problem, nil
		case toolNotInstalled:
			u.coverage = false
		case toolResolved:
			u.noCov = u.noCov || t.name == "pytest-cov"
			record(out.ToolVersions, r.name, r.version)
			record(out.PinnedBy, r.name, r.pinnedBy)
			if r.untracked && !slices.Contains(out.Untracked, r.name) {
				out.Untracked = append(out.Untracked, r.name)
			}
		}
	}
	return "", nil
}

func (u *campaignUnit) temp() string { return filepath.Join(u.dir, "t") }

func (u *campaignUnit) python() string { return u.c.units[u.orig].python }

// pytest runs the plugin in the copy. A run that ctx stopped still returns the events it wrote.
func (u *campaignUnit) pytest(ctx context.Context, env []string, args ...string) (campaignLog, adapterkit.ExecResult, error) {
	u.logs++
	base := filepath.Join(u.dir, "pytest-"+strconv.Itoa(u.logs))
	args = append([]string{"-m", "pytest", "-p", "no:cacheprovider", "-p", "randomly", "-p", "hypothesispytest", "-p", pluginModule, "-q", "--tb=short",
		"--maxfail=0", "--continue-on-collection-errors", "--randomly-seed=" + u.c.seed, "--hypothesis-profile=assure-campaign"}, args...)
	cmd := exec.CommandContext(ctx, u.python(), args...)
	cmd.Dir = u.unit
	cmd.Env = append(append(cmd.Environ(), u.env...), append(env, "ASSURE_CAMPAIGN_LOG="+base+".jsonl")...)
	res, err := adapterkit.RunLogged(ctx, cmd, base+".log")
	if err != nil && ctx.Err() == nil {
		return campaignLog{}, res, err
	}
	log, err := readCampaignLog(base + ".jsonl")
	return log, res, err
}

// exited describes a pytest run that ended without the result it was run for.
func exited(res adapterkit.ExecResult) error {
	if res.Code == -1 {
		return errors.New("a signal ended pytest: " + adapterkit.CapText(res.Output))
	}
	return fmt.Errorf("pytest exited %d: %s", res.Code, adapterkit.CapText(res.Output))
}
