package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/hello-world-bfree/assure/internal/adapterkit"
	"github.com/hello-world-bfree/assure/internal/adapterproto"
)

// campaignEvent is one line the plugin writes.
type campaignEvent struct {
	Event      string `json:"event"`
	ID         string `json:"id"`
	File       string `json:"file"`
	Name       string `json:"name"`
	Select     string `json:"select"`
	When       string `json:"when"`
	Outcome    string `json:"outcome"`
	Text       string `json:"text"`
	Statistics string `json:"statistics"`
}

type campaignLog struct {
	collected []campaignEvent
	started   []campaignEvent
	broken    []campaignEvent
	results   []campaignEvent
}

func readCampaignLog(file string) (campaignLog, error) {
	var l campaignLog
	data, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return l, nil
	}
	if err != nil {
		return l, err
	}
	lines := bytes.Split(data, []byte("\n"))
	// A killed run can leave its last line unfinished.
	for _, line := range lines[:len(lines)-1] {
		var e campaignEvent
		if err := json.Unmarshal(line, &e); err != nil {
			return l, fmt.Errorf("campaign log: %w", err)
		}
		switch e.Event {
		case "collected":
			l.collected = append(l.collected, e)
		case "started":
			l.started = append(l.started, e)
		case "broken":
			l.broken = append(l.broken, e)
		case "result":
			l.results = append(l.results, e)
		}
	}
	return l, nil
}

// failure is the first failing result.
func (l campaignLog) failure() (campaignEvent, bool) {
	for _, r := range l.results {
		if r.Outcome == "failed" {
			return r, true
		}
	}
	return campaignEvent{}, false
}

// unfinished is a test that started and has no result, because it ended the process.
func (l campaignLog) unfinished() (campaignEvent, bool) {
	for _, s := range l.started {
		if !slices.ContainsFunc(l.results, func(r campaignEvent) bool { return r.ID == s.ID }) {
			return s, true
		}
	}
	return campaignEvent{}, false
}

func (l campaignLog) passed() bool {
	return slices.ContainsFunc(l.results, func(r campaignEvent) bool { return r.Outcome == "passed" })
}

// Hypothesis dropped the word "examples" from this line between 6.156 and 6.165.
var triedLine = regexp.MustCompile(`(?m)during (?:reuse|generate) phase .*\n.*\n\s+- (\d+) passing(?: examples)?, (\d+) failing`)

// inputs adds up the examples Hypothesis tried before any shrinking. ok is false when it reported none, since the
// format of its statistics is not a stable interface.
func (l campaignLog) inputs() (total int64, ok bool) {
	for _, r := range l.results {
		for _, m := range triedLine.FindAllStringSubmatch(r.Statistics, -1) {
			for _, s := range m[1:] {
				if n, err := strconv.ParseInt(s, 10, 64); err == nil {
					total, ok = total+n, true
				}
			}
		}
	}
	return total, ok
}

// pyTarget is a property or a sensitivity declaration. A parameterized property is a single target.
type pyTarget struct {
	u          *campaignUnit
	path, name string
	foundBy    string
	kind       string // as in the campaign response
	near       bool   // beside a scoped file, or paired with one by name
}

func (t pyTarget) report(status, reason string) adapterproto.CampaignTarget {
	return adapterproto.CampaignTarget{Name: t.name, Path: t.path, Kind: t.kind, FoundBy: t.foundBy, Status: status, Reason: reason}
}

func (t pyTarget) file() string { return filepath.Join(t.u.root, filepath.FromSlash(t.path)) }

const lateDiscovery = "the budget ended before target discovery had finished"

// discover returns the targets to run, and those whose outcome is already known.
func (u *campaignUnit) discover(ctx context.Context, ca adapterkit.CampaignArgs, sources []string) (ready []pyTarget, settled []adapterproto.CampaignTarget, err error) {
	unit := adapterkit.RelSlash(u.c.root, u.orig)
	foundBy := "coverage"
	covered, cached := adapterkit.ReadCoverage(ca.CoverageCache, unit)
	switch {
	case cached:
	case u.coverage:
		if covered, settled, err = u.gather(ctx); err != nil {
			return nil, nil, err
		}
		files, err := u.declarations()
		if err != nil {
			return nil, nil, err
		}
		scans, unscanned := u.firstScans(ctx, foundBy, files)
		covered, settled = append(covered, scans...), append(settled, unscanned...)
		if len(settled) == 0 {
			if err := adapterkit.WriteCoverage(ca.CoverageCache, unit, covered); err != nil {
				return nil, nil, err
			}
		}
	default:
		foundBy = "name"
		if covered, settled, err = u.pairByName(ctx, sources); err != nil {
			return nil, nil, err
		}
		scans, unscanned := u.firstScans(ctx, foundBy, u.declarationsByName(sources))
		covered, settled = append(covered, scans...), append(settled, unscanned...)
	}
	var paired []string
	for _, s := range sources {
		paired = append(paired, fuzzFiles(u.c.root, u.orig, s)...)
		paired = append(paired, declarationFiles(u.c.root, u.orig, s)...)
	}
	for _, c := range covered {
		t := pyTarget{u: u, path: c.Path, name: c.Name, foundBy: foundBy, kind: c.Kind, near: ca.Scope.Beside(c.Path) || slices.Contains(paired, c.Path)}
		switch {
		case foundBy == "coverage" && !c.LinesUnknown && !c.Reaches(ca.Scope):
		case c.Failure != "":
			settled = append(settled, t.report("failing", c.Failure))
		default:
			ready = append(ready, t)
		}
	}
	return ready, settled, nil
}

// gather runs every property of the unit once with the fixed seed, recording the lines each runs.
func (u *campaignUnit) gather(ctx context.Context) ([]adapterkit.CoveredTarget, []adapterproto.CampaignTarget, error) {
	data := filepath.Join(u.dir, "coverage.data")
	rc, err := u.coverageConfig()
	if err != nil {
		return nil, nil, err
	}
	covered, settled, ids, err := u.runOnce(ctx, "coverage", []string{"COVERAGE_FILE=" + data},
		"-p", "pytest_cov", "--cov", "--cov-config="+rc, "--cov-context=test", "--cov-report=")
	if err != nil || len(covered) == 0 {
		return nil, settled, err
	}
	if err := u.addLines(ctx, data, covered, ids); err != nil {
		if ctx.Err() == nil {
			return nil, nil, err
		}
		for _, c := range covered {
			settled = append(settled, pyTarget{path: c.Path, name: c.Name, foundBy: "coverage"}.report("not-run", lateDiscovery))
		}
		return nil, settled, nil
	}
	return covered, settled, nil
}

// coverageConfig writes the configuration of discovery runs.
func (u *campaignUnit) coverageConfig() (string, error) {
	rc := filepath.Join(u.dir, "coveragerc")
	// Coverage's default core on Python 3.14 does not support contexts.
	return rc, os.WriteFile(rc, []byte("[run]\nbranch = False\ncore = ctrace\nsource =\n    "+u.unit+"\n"), 0o644)
}

func (u *campaignUnit) pairByName(ctx context.Context, sources []string) ([]adapterkit.CoveredTarget, []adapterproto.CampaignTarget, error) {
	var files []string
	for _, s := range sources {
		for _, f := range fuzzFiles(u.c.root, u.orig, s) {
			// An ignored file is not in the copy.
			if p := filepath.Join(u.root, filepath.FromSlash(f)); adapterkit.Exists(p) {
				files = append(files, p)
			}
		}
	}
	if len(files) == 0 {
		return nil, nil, nil
	}
	slices.Sort(files)
	covered, settled, _, err := u.runOnce(ctx, "name", nil, append(u.withoutCoverage(), slices.Compact(files)...)...)
	return covered, settled, err
}

// withoutCoverage undoes a --cov in the project's own options, which would slow every round.
func (u *campaignUnit) withoutCoverage() []string {
	if !u.noCov {
		return nil
	}
	return []string{"-p", "pytest_cov", "--no-cov"}
}

type targetKey struct{ path, name string }

// runOnce runs properties with the fixed seed. covered holds those with a result, without their
// lines; ids maps pytest's node ids to them.
func (u *campaignUnit) runOnce(ctx context.Context, foundBy string, env []string, args ...string) (covered []adapterkit.CoveredTarget, settled []adapterproto.CampaignTarget, ids map[string]targetKey, err error) {
	log, res, err := u.pytest(ctx, env, append([]string{"--hypothesis-seed=" + u.c.seed}, args...)...)
	if err != nil {
		return nil, nil, nil, err
	}
	late := ctx.Err() != nil
	if late && len(log.collected) == 0 {
		settled, err = u.neverListed(foundBy)
		return nil, settled, nil, err
	}
	stopped := ""
	if !late && !slices.Contains([]int{0, 1, 2, 5}, res.Code) {
		stopped = "target discovery: " + exited(res).Error()
		if len(log.collected) == 0 {
			return nil, nil, nil, errors.New(stopped)
		}
	}
	for _, b := range u.brokenFiles(log) {
		settled = append(settled, pyTarget{path: b.File, name: collectionCase, foundBy: foundBy}.report("not-run", "its file does not collect: "+adapterkit.CapText([]byte(u.withoutCopy(b.Text)))))
	}
	ids = map[string]targetKey{}
	var order []targetKey
	for _, e := range log.collected {
		k := targetKey{relTo(u.root, e.File), e.Name}
		// A test above the manifest root has no path to report.
		if !filepath.IsLocal(filepath.FromSlash(k.path)) {
			continue
		}
		if !slices.Contains(order, k) {
			order = append(order, k)
		}
		ids[e.ID] = k
	}
	finished, failures := firstRun(log, ids)
	slices.SortFunc(order, func(a, b targetKey) int { return strings.Compare(a.path+"\x00"+a.name, b.path+"\x00"+b.name) })
	for _, k := range order {
		t := pyTarget{path: k.path, name: k.name, foundBy: foundBy}
		switch {
		case late:
			settled = append(settled, t.report("not-run", lateDiscovery))
		case stopped != "":
			settled = append(settled, t.report("not-run", stopped))
		case !finished[k]:
			settled = append(settled, t.report("not-run", "pytest stopped before running it"))
		default:
			covered = append(covered, adapterkit.CoveredTarget{Path: k.path, Name: k.name, Failure: failures[k]})
		}
	}
	return covered, settled, ids, nil
}

// neverListed reports a budget that ended before pytest named any test. Without an entry, the unit
// would look measured, and an empty coverage map would be cached.
func (u *campaignUnit) neverListed(foundBy string) ([]adapterproto.CampaignTarget, error) {
	const reason = "the budget ended before pytest had listed the unit's tests"
	file := path.Join(adapterkit.RelSlash(u.c.root, u.orig), "pyproject.toml")
	if !filepath.IsLocal(filepath.FromSlash(file)) {
		return nil, errors.New(reason)
	}
	return []adapterproto.CampaignTarget{pyTarget{path: file, name: collectionCase, foundBy: foundBy}.report("not-run", reason)}, nil
}

func firstRun(log campaignLog, ids map[string]targetKey) (finished map[targetKey]bool, failures map[targetKey]string) {
	finished, failures = map[targetKey]bool{}, map[targetKey]string{}
	for _, r := range log.results {
		k, ok := ids[r.ID]
		if !ok {
			continue
		}
		finished[k] = true
		if r.Outcome == "failed" && failures[k] == "" {
			failures[k] = "fails with its fixed seed in a copy of the work tree: " + adapterkit.CapText([]byte(r.Text))
		}
	}
	return finished, failures
}

// brokenFiles lists the test files that mention Hypothesis and do not collect. Which properties they
// hold is unknown, so the file is reported.
func (u *campaignUnit) brokenFiles(log campaignLog) []campaignEvent {
	var out []campaignEvent
	for _, b := range log.broken {
		file := pytestFile(u.tree, u.unit, b.File)
		b.File = relTo(u.root, file)
		src, err := os.ReadFile(file)
		if err != nil || !bytes.Contains(src, []byte("hypothesis")) || !filepath.IsLocal(filepath.FromSlash(b.File)) ||
			slices.ContainsFunc(out, func(o campaignEvent) bool { return o.File == b.File }) {
			continue
		}
		out = append(out, b)
	}
	return out
}

// sourceContexts gives the lines that ran in each source file of the unit, by coverage context.
func (u *campaignUnit) sourceContexts(ctx context.Context, data string) (map[string]map[string][]int, error) {
	files, err := unitFiles(u.c.root, u.c.top, u.orig)
	if err != nil {
		return nil, err
	}
	source := map[string]bool{}
	for _, f := range files {
		role, _, err := classify(f)
		if err != nil {
			return nil, err
		}
		source[f] = role == "source"
	}
	// -I makes Python ignore the environment, so the bytecode directory is an option.
	cmd := exec.CommandContext(ctx, u.python(), "-I", "-X", "pycache_prefix="+filepath.Join(u.dir, "pycache"), "-c", helperScript, "contexts", data)
	cmd.Dir = u.unit
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("reading discovery coverage: %w: %s", err, adapterkit.CapText(stderr.Bytes()))
	}
	var out map[string]map[string]map[string][]int
	if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
		return nil, fmt.Errorf("reading discovery coverage: %w", err)
	}
	ran := map[string]map[string][]int{}
	for name, contexts := range out[data] {
		if rel := relTo(u.root, name); source[rel] {
			ran[rel] = contexts
		}
	}
	return ran, nil
}

// addLines fills in the source lines each target ran, from the coverage data's test contexts.
func (u *campaignUnit) addLines(ctx context.Context, data string, covered []adapterkit.CoveredTarget, ids map[string]targetKey) error {
	files, err := u.sourceContexts(ctx, data)
	if err != nil {
		return err
	}
	lines := map[targetKey]map[string][]int{}
	for rel, contexts := range files {
		for context, ran := range contexts {
			// pytest-cov names a context <node id>|<phase>, and a parameter in the id can hold a "|".
			i := strings.LastIndex(context, "|")
			if i < 0 {
				continue
			}
			k, ok := ids[context[:i]]
			if !ok {
				continue
			}
			if lines[k] == nil {
				lines[k] = map[string][]int{}
			}
			lines[k][rel] = append(lines[k][rel], ran...)
		}
	}
	for i, c := range covered {
		covered[i].Lines = lines[targetKey{c.Path, c.Name}]
		for f, ls := range covered[i].Lines {
			slices.Sort(ls)
			covered[i].Lines[f] = slices.Compact(ls)
		}
	}
	return nil
}
