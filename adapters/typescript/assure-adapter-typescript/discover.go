package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/hello-world-bfree/assure/internal/adapterkit"
	"github.com/hello-world-bfree/assure/internal/adapterproto"
)

// tsTarget is a test file, because vitest reports coverage per run and starting it once per test
// would multiply its startup cost.
type tsTarget struct {
	u       *campaignUnit
	path    string
	foundBy string
}

func (t tsTarget) name() string { return path.Base(t.path) }

func (t tsTarget) file() string { return filepath.Join(t.u.root, filepath.FromSlash(t.path)) }

func (t tsTarget) report(status, reason string) adapterproto.CampaignTarget {
	rep := adapterproto.CampaignTarget{Name: t.name(), Path: t.path, FoundBy: t.foundBy, Status: status, Reason: reason}
	if t.isScan() {
		rep.Kind = adapterproto.SensitivityTarget
	}
	return rep
}

const lateDiscovery = "the budget ended before target discovery had finished"

// discover returns the test files to fuzz, and those whose outcome is already known.
func (u *campaignUnit) discover(ctx context.Context, ca adapterkit.CampaignArgs, sources []string) (ready []tsTarget, settled []adapterproto.CampaignTarget, err error) {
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
		if covered, settled, err = u.firstRuns(ctx, foundBy, u.pairByName(sources)); err != nil {
			return nil, nil, err
		}
		scans, unscanned := u.firstScans(ctx, foundBy, u.declarationsByName(sources))
		covered, settled = append(covered, scans...), append(settled, unscanned...)
	}
	for _, c := range covered {
		t := tsTarget{u: u, path: c.Path, foundBy: foundBy}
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

func (u *campaignUnit) gather(ctx context.Context) ([]adapterkit.CoveredTarget, []adapterproto.CampaignTarget, error) {
	files, err := u.propertyFiles(ctx)
	if err != nil && ctx.Err() != nil {
		settled, err := u.neverListed()
		return nil, settled, err
	}
	if err != nil {
		return nil, nil, err
	}
	return u.firstRuns(ctx, "coverage", files)
}

// Matches import, export-from, dynamic import and require.
var importsFastCheck = regexp.MustCompile(`\b(?:from|import|require)\s*\(?\s*["'](?:fast-check|@fast-check/vitest)["']`)

// propertyFiles lists the test files that vitest runs with the project's own options and that import
// fast-check.
func (u *campaignUnit) propertyFiles(ctx context.Context) ([]string, error) {
	base := filepath.Join(u.dir, "list")
	res, err := u.exec(ctx, base, nil, "list", "--filesOnly", "--json="+base+".json")
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(base + ".json")
	if res.Code != 0 || err != nil {
		return nil, fmt.Errorf("listing test files: %w", u.exited(res))
	}
	var listed []struct {
		File string `json:"file"`
	}
	if err := json.Unmarshal(data, &listed); err != nil {
		return nil, fmt.Errorf("listing test files: %w", err)
	}
	names := map[string]bool{}
	for _, l := range listed {
		names[l.File] = true
	}
	var out []string
	for _, l := range listed {
		// A link to another listed file would run its tests twice.
		if real := realPath(l.File); real != l.File && names[real] {
			continue
		}
		file := adapterkit.RelSlash(u.root, l.File)
		// A test above the manifest root has no path to report.
		if !filepath.IsLocal(filepath.FromSlash(file)) {
			continue
		}
		src, err := os.ReadFile(l.File)
		if err != nil {
			return nil, err
		}
		if importsFastCheck.Match(src) {
			out = append(out, file)
		}
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// neverListed reports a budget that ended before vitest named any test file. Without an entry, the
// unit would look measured, and an empty coverage map would be cached.
func (u *campaignUnit) neverListed() ([]adapterproto.CampaignTarget, error) {
	const reason = "the budget ended before vitest had listed the unit's test files"
	file := path.Join(adapterkit.RelSlash(u.c.root, u.orig), "package.json")
	if !filepath.IsLocal(filepath.FromSlash(file)) {
		return nil, errors.New(reason)
	}
	return []adapterproto.CampaignTarget{{Name: "(test files)", Path: file, FoundBy: "coverage", Status: "not-run", Reason: reason}}, nil
}

func (u *campaignUnit) pairByName(sources []string) []string {
	var out []string
	for _, s := range sources {
		for _, f := range fuzzFiles(u.c.root, s) {
			// An ignored file is not in the copy.
			if adapterkit.Exists(filepath.Join(u.root, filepath.FromSlash(f))) {
				out = append(out, f)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// firstRuns runs each file once with the fixed seed. covered holds those that finished.
func (u *campaignUnit) firstRuns(ctx context.Context, foundBy string, files []string) (covered []adapterkit.CoveredTarget, settled []adapterproto.CampaignTarget, err error) {
	for _, f := range files {
		t := tsTarget{u: u, path: f, foundBy: foundBy}
		c, err := t.firstRun(ctx)
		switch {
		case ctx.Err() != nil:
			settled = append(settled, t.report("not-run", lateDiscovery))
		case err != nil:
			settled = append(settled, t.report("not-run", t.u.withoutCopy(err.Error())))
		default:
			covered = append(covered, c)
		}
	}
	return covered, settled, nil
}

func (t tsTarget) firstRun(ctx context.Context) (adapterkit.CoveredTarget, error) {
	c := adapterkit.CoveredTarget{Path: t.path, Name: t.name(), Lines: map[string][]int{}}
	if err := ctx.Err(); err != nil {
		return c, err
	}
	args, reports, err := t.coverageArgs()
	if err != nil {
		return c, err
	}
	run, err := t.u.vitest(ctx, t.u.seed, t.file(), args...)
	if err != nil {
		return c, err
	}
	failed, err := t.verdict(run)
	if errors.Is(err, errSkipped) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	if failed != nil {
		c.Failure = "fails with its fixed seed in a copy of the work tree: " + t.counterexample(*failed)
	}
	if t.foundBy != "coverage" {
		return c, nil
	}
	lines, err := t.u.sourceLines(filepath.Join(reports, "coverage-final.json"))
	if err != nil && failed == nil {
		return c, fmt.Errorf("its coverage is unreadable: %w", err)
	}
	if err != nil {
		c.LinesUnknown = true
		return c, nil //nolint:nilerr // The failure is reported even when its coverage was lost.
	}
	c.Lines = lines
	// A worker that dies takes its coverage with it, and vitest can still write a report without it.
	c.LinesUnknown = failed != nil && len(lines) == 0 && len(run.errors.Unhandled) > 0
	return c, nil
}

// coverageArgs are the options of a discovery run. reports is where vitest then writes the coverage.
func (t tsTarget) coverageArgs() (args []string, reports string, err error) {
	reports = filepath.Join(t.u.dir, "coverage")
	if t.foundBy != "coverage" {
		return []string{"--coverage.enabled=false"}, reports, nil
	}
	return []string{"--coverage.enabled", "--coverage.provider=v8", "--coverage.reporter=json", "--coverage.reportOnFailure", "--coverage.reportsDirectory=" + reports}, reports, os.RemoveAll(reports)
}

func (u *campaignUnit) sourceLines(report string) (map[string][]int, error) {
	data, err := os.ReadFile(report)
	if err != nil {
		return nil, err
	}
	var files map[string]istanbulFile
	if err := json.Unmarshal(data, &files); err != nil {
		return nil, err
	}
	out := map[string][]int{}
	for name, f := range files {
		rel := relTo(u.root, name)
		if !filepath.IsLocal(filepath.FromSlash(rel)) {
			continue
		}
		role, _, err := classify(rel)
		if err != nil {
			return nil, err
		}
		if lines := ranLines(f); role == "source" && len(lines) > 0 {
			out[rel] = lines
		}
	}
	return out, nil
}

// tsFailure is the first failure of a run.
type tsFailure struct {
	test string // "" when it belongs to no test
	text string
}

func (f tsFailure) String() string {
	if f.test == "" {
		return f.text
	}
	return f.test + "\n" + f.text
}

var errSkipped = errors.New("every test in the file is skipped")

// outsideError is a file that fails outside its tests, as when it does not load or a hook fails.
type outsideError struct{ text string }

func (e outsideError) Error() string {
	return "it fails outside its tests: " + adapterkit.CapText([]byte(e.text))
}

// verdict reads a finished run. err is why the run does not count as one.
func (t tsTarget) verdict(run vitestRun) (*tsFailure, error) {
	if run.report == nil {
		if run.Code == -1 {
			return &tsFailure{text: t.u.exited(run.ExecResult).Error()}, nil
		}
		return nil, t.u.exited(run.ExecResult)
	}
	// A config with projects gives a file one result for each project that runs it.
	var files []vitestFile
	var tests []vitestAssertion
	for _, f := range run.report.TestResults {
		if adapterkit.RelSlash(t.u.root, f.Name) == t.path {
			files, tests = append(files, f), append(tests, f.AssertionResults...)
		}
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("vitest did not run it: %w", t.u.exited(run.ExecResult))
	}
	status := func(s string) int {
		return slices.IndexFunc(tests, func(a vitestAssertion) bool { return a.Status == s })
	}
	if i := status("failed"); i >= 0 {
		return &tsFailure{test: fullName(tests[i]), text: strings.Join(tests[i].FailureMessages, "\n")}, nil
	}
	if i := slices.IndexFunc(files, func(f vitestFile) bool { return f.Status == "failed" }); i >= 0 {
		text := cmp.Or(files[i].Message, strings.Join(run.errors.Hooks, "\n"))
		if printedSeed.MatchString(text) {
			return &tsFailure{text: text}, nil
		}
		return nil, outsideError{t.u.withoutCopy(text)}
	}
	if run.Code != 0 && len(run.errors.Unhandled) > 0 {
		f := &tsFailure{text: strings.Join(run.errors.Unhandled, "\n")}
		if i := status("pending"); i >= 0 {
			f.test = fullName(tests[i])
		}
		return f, nil
	}
	if run.Code != 0 {
		return nil, t.u.exited(run.ExecResult)
	}
	if status("passed") < 0 {
		return nil, errSkipped
	}
	return nil, nil
}

func fullName(a vitestAssertion) string {
	return strings.Join(append(slices.Clone(a.AncestorTitles), a.Title), " > ")
}

// withoutCopy drops the copy's place, which no longer exists when the text is read. A text to be cut
// short must lose it first, or the cut could leave part of a path.
func (u *campaignUnit) withoutCopy(text string) string {
	const sep = string(filepath.Separator)
	var pairs []string
	if u.unit != "" {
		pairs = append(pairs, u.unit+sep, "")
	}
	if u.tree != "" {
		pairs = append(pairs, u.tree+sep, "", u.tree, ".")
	}
	if u.dir != "" {
		pairs = append(pairs, u.temp(), "$TMPDIR", u.dir+sep, "")
	}
	return strings.NewReplacer(pairs...).Replace(text)
}
