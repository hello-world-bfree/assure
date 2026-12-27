package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hello-world-bfree/assure/internal/adapterkit"
	"github.com/hello-world-bfree/assure/internal/adapterproto"
)

// scanDriver is a test file that runs the declaration DECLARATION names. It is compiled by the
// project's own vitest, so its transforms and aliases apply to the declaration.
//
//go:embed scan_driver.mts.txt
var scanDriver string

func isDeclaration(p string) bool {
	return slices.ContainsFunc(sourceExts, func(e string) bool { return strings.HasSuffix(p, ".sensitivity."+e) })
}

func (t tsTarget) isScan() bool { return isDeclaration(t.path) }

// declarations lists the sensitivity files that are in the copy, with those of the packages nested in the
// unit: vitest lists their property tests too, and one of either can reach the scope.
func (u *campaignUnit) declarations() ([]string, error) {
	var out []string
	err := filepath.WalkDir(u.unit, func(p string, e fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if e.IsDir() {
			if e.Name() == "node_modules" {
				return fs.SkipDir
			}
			return nil
		}
		f := adapterkit.RelSlash(u.root, p)
		// A file above the manifest root has no path to report.
		if isDeclaration(f) && filepath.IsLocal(filepath.FromSlash(f)) {
			out = append(out, f)
		}
		return nil
	})
	return out, err
}

// nested reports whether a package inside the unit holds the file.
func (u *campaignUnit) nested(file string) bool {
	for dir := filepath.Dir(filepath.Join(u.root, filepath.FromSlash(file))); dir != u.unit && dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if adapterkit.Exists(filepath.Join(dir, "package.json")) {
			return true
		}
	}
	return false
}

func (u *campaignUnit) declarationsByName(sources []string) []string {
	var out []string
	for _, s := range sources {
		stem := strings.TrimSuffix(s, path.Ext(s))
		for _, e := range sourceExts {
			if f := stem + ".sensitivity." + e; u.copied(f) {
				out = append(out, f)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (u *campaignUnit) copied(file string) bool {
	return adapterkit.Exists(filepath.Join(u.root, filepath.FromSlash(file)))
}

// firstScans runs each declaration at its base points.
func (u *campaignUnit) firstScans(ctx context.Context, foundBy string, files []string) (covered []adapterkit.CoveredTarget, settled []adapterproto.CampaignTarget) {
	for _, f := range files {
		t := tsTarget{u: u, path: f, foundBy: foundBy}
		c, malformed, err := t.firstScan(ctx)
		switch {
		case ctx.Err() != nil:
			settled = append(settled, t.report("not-run", lateDiscovery))
		case err != nil:
			settled = append(settled, t.report("not-run", t.u.withoutCopy(err.Error())))
		case malformed != nil:
			settled = append(settled, *malformed)
		case c.LinesUnknown && u.nested(f):
			// It may need the config of its own package, so this is no evidence of a failing calculation.
			settled = append(settled, t.report("not-run", "it fails with the config of the package that holds its own: "+c.Failure))
		default:
			covered = append(covered, c)
		}
	}
	return covered, settled
}

func (t tsTarget) firstScan(ctx context.Context) (c adapterkit.CoveredTarget, malformed *adapterproto.CampaignTarget, err error) {
	c = adapterkit.CoveredTarget{Path: t.path, Name: t.name(), Kind: adapterproto.SensitivityTarget, Lines: map[string][]int{}}
	if err := ctx.Err(); err != nil {
		return c, nil, err
	}
	args, reports, err := t.coverageArgs()
	if err != nil {
		return c, nil, err
	}
	s, err := t.scan(ctx, true, args...)
	if err != nil {
		return c, nil, err
	}
	if s.Malformed != "" {
		rep, _ := s.Report(t.report("", ""))
		return c, &rep, nil
	}
	c.Failure = s.Failure
	if t.foundBy != "coverage" {
		return c, nil, nil
	}
	lines, err := t.u.sourceLines(filepath.Join(reports, "coverage-final.json"))
	if err != nil && c.Failure == "" {
		return c, nil, fmt.Errorf("its coverage is unreadable: %w", err)
	}
	if err == nil {
		c.Lines = lines
	}
	c.LinesUnknown = c.Failure != "" && len(c.Lines) == 0
	return c, nil, nil
}

func (t tsTarget) scanTarget(ctx context.Context, share time.Duration) (adapterproto.CampaignTarget, []adapterproto.Measurement) {
	start := time.Now()
	run, cancel := context.WithTimeout(ctx, share)
	defer cancel()
	s, err := t.scan(run, false, "--coverage.enabled=false")
	rep := t.report("not-run", "")
	rep.Seconds = time.Since(start).Seconds()
	if err != nil {
		rep.Reason = err.Error()
		return rep, nil
	}
	return s.Report(rep)
}

// scan runs the declaration's driver until ctx is done.
func (t tsTarget) scan(ctx context.Context, baseOnly bool, args ...string) (adapterkit.Scan, error) {
	driver := tsTarget{u: t.u, path: t.path + ".assure-scan.test.ts"}
	name, err := json.Marshal("./" + t.name())
	if err != nil {
		return adapterkit.Scan{}, err
	}
	if err := os.WriteFile(driver.file(), []byte("const DECLARATION = "+string(name)+";\n"+scanDriver), 0o644); err != nil {
		return adapterkit.Scan{}, err
	}
	results := filepath.Join(t.u.dir, "scan-"+strconv.Itoa(t.u.logs)+".jsonl")
	env := []string{"ASSURE_CAMPAIGN_DECLARATION=" + t.file(), "ASSURE_SCAN_FILE=" + results, "ASSURE_SCAN_BASE_ONLY="}
	if baseOnly {
		env[2] += "1"
	}
	run, err := t.u.vitestEnv(ctx, env, t.u.seed, driver.file(), args...)
	stopped := ctx.Err() != nil
	if err != nil && !stopped {
		return adapterkit.Scan{}, err
	}
	if err := t.u.cleanResults(results); err != nil {
		return adapterkit.Scan{}, err
	}
	s, err := adapterkit.ReadScan(results, t.path, t.name(), baseOnly)
	if err != nil {
		return s, err
	}
	if !stopped {
		s.Crashed(t.path, t.name(), driver.ended(run))
	}
	return s, nil //nolint:nilerr // The error only says that the campaign stopped the driver.
}

// cleanResults drops the copy's place before ReadScan cuts long errors short.
func (u *campaignUnit) cleanResults(file string) error {
	data, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return os.WriteFile(file, []byte(u.withoutCopy(string(data))), 0o644)
}

// ended is why a driver stopped before its last run.
func (t tsTarget) ended(run vitestRun) string {
	failed, err := t.verdict(run)
	switch {
	case failed != nil:
		err = errors.New(t.u.withoutCopy(stackFrame.ReplaceAllString(failed.text, "")))
	case err == nil:
		err = t.u.exited(run.ExecResult)
	}
	return "vitest ended before the run did: " + adapterkit.CapText([]byte(err.Error()))
}
