package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hello-world-bfree/assure/internal/adapterkit"
	"github.com/hello-world-bfree/assure/internal/adapterproto"
)

//go:embed scan_driver.py
var scanDriver []byte

const declarationSuffix = "_sensitivity.py"

// isDeclaration leaves out test_case_sensitivity.py and the like, which pytest collects.
func isDeclaration(p string) bool {
	return strings.HasSuffix(p, declarationSuffix) && !strings.HasPrefix(path.Base(p), "test_")
}

func (t pyTarget) isScan() bool { return t.kind == adapterproto.SensitivityTarget }

func (u *campaignUnit) scanTarget(file, foundBy string) pyTarget {
	return pyTarget{u: u, path: file, name: path.Base(file), foundBy: foundBy, kind: adapterproto.SensitivityTarget}
}

// declarations lists the sensitivity files that are in the copy, with those of the projects nested in the
// unit: pytest collects their properties too, and one of either can reach the scope.
func (u *campaignUnit) declarations() ([]string, error) {
	var out []string
	err := filepath.WalkDir(u.unit, func(p string, e fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		f := adapterkit.RelSlash(u.root, p)
		// A file above the manifest root has no path to report.
		if !e.IsDir() && isDeclaration(f) && filepath.IsLocal(filepath.FromSlash(f)) {
			out = append(out, f)
		}
		return nil
	})
	return out, err
}

// nested reports whether a project inside the unit holds the file.
func (u *campaignUnit) nested(file string) bool {
	owner, ok := unitOf(u.tree, filepath.Dir(filepath.Join(u.root, filepath.FromSlash(file))))
	return ok && owner != u.unit
}

// declarationFiles gives a source file's declarations that exist, in the places fuzzFiles looks.
func declarationFiles(root, unit, src string) []string {
	return pairedFiles(root, unit, src, strings.TrimSuffix(path.Base(src), ".py")+declarationSuffix)
}

func (u *campaignUnit) declarationsByName(sources []string) []string {
	var out []string
	for _, s := range sources {
		for _, f := range declarationFiles(u.c.root, u.orig, s) {
			// An ignored file is not in the copy.
			if isDeclaration(f) && adapterkit.Exists(filepath.Join(u.root, filepath.FromSlash(f))) {
				out = append(out, f)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// firstScans runs each declaration at its base points.
func (u *campaignUnit) firstScans(ctx context.Context, foundBy string, files []string) (covered []adapterkit.CoveredTarget, settled []adapterproto.CampaignTarget) {
	for _, f := range files {
		t := u.scanTarget(f, foundBy)
		c, malformed, err := t.firstScan(ctx)
		switch {
		case ctx.Err() != nil:
			settled = append(settled, t.report("not-run", lateDiscovery))
		case err != nil:
			settled = append(settled, t.report("not-run", u.withoutCopy(err.Error())))
		case malformed != nil:
			settled = append(settled, *malformed)
		case c.LinesUnknown && u.nested(f):
			// It may need the environment of its own project, so this is no evidence of a failing calculation.
			settled = append(settled, t.report("not-run", "it fails in the environment of the project that holds its own: "+c.Failure))
		default:
			covered = append(covered, c)
		}
	}
	return covered, settled
}

func (t pyTarget) firstScan(ctx context.Context) (c adapterkit.CoveredTarget, malformed *adapterproto.CampaignTarget, err error) {
	c = adapterkit.CoveredTarget{Path: t.path, Name: t.name, Kind: t.kind, Lines: map[string][]int{}}
	if err := ctx.Err(); err != nil {
		return c, nil, err
	}
	env := []string{"ASSURE_SCAN_BASE_ONLY=1"}
	data := filepath.Join(t.u.dir, "scan-"+strconv.Itoa(t.u.logs+1)+".coverage")
	if t.foundBy == "coverage" {
		rc, err := t.u.coverageConfig()
		if err != nil {
			return c, nil, err
		}
		env = append(env, "ASSURE_SCAN_COVERAGE="+rc, "COVERAGE_FILE="+data)
	}
	s, err := t.scan(ctx, true, env...)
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
	// A driver that did not reach its end leaves no coverage.
	if adapterkit.Exists(data) {
		if c.Lines, err = t.u.scanLines(ctx, data); err != nil {
			return c, nil, err
		}
	} else if c.Failure == "" {
		return c, nil, errors.New("its driver recorded no coverage")
	}
	c.LinesUnknown = c.Failure != "" && len(c.Lines) == 0
	return c, nil, nil
}

func (u *campaignUnit) scanLines(ctx context.Context, data string) (map[string][]int, error) {
	files, err := u.sourceContexts(ctx, data)
	if err != nil {
		return nil, err
	}
	out := map[string][]int{}
	for f, contexts := range files {
		for _, ran := range contexts {
			out[f] = append(out[f], ran...)
		}
		slices.Sort(out[f])
		out[f] = slices.Compact(out[f])
	}
	return out, nil
}

func (t pyTarget) scanShare(ctx context.Context, share time.Duration) (adapterproto.CampaignTarget, []adapterproto.Measurement) {
	start := time.Now()
	run, cancel := context.WithTimeout(ctx, share)
	defer cancel()
	s, err := t.scan(run, false)
	rep := t.report("not-run", "")
	rep.Seconds = time.Since(start).Seconds()
	if err != nil {
		rep.Reason = t.u.withoutCopy(err.Error())
		return rep, nil
	}
	return s.Report(rep)
}

// scan runs the declaration's driver until ctx is done.
func (t pyTarget) scan(ctx context.Context, baseOnly bool, env ...string) (adapterkit.Scan, error) {
	u := t.u
	u.logs++
	base := filepath.Join(u.dir, "scan-"+strconv.Itoa(u.logs))
	driver, results := filepath.Join(u.dir, "scan_driver.py"), base+".jsonl"
	if err := os.WriteFile(driver, scanDriver, 0o644); err != nil {
		return adapterkit.Scan{}, err
	}
	cmd := exec.CommandContext(ctx, u.python(), driver, t.file(), results)
	cmd.Dir = u.unit
	cmd.Env = append(append(cmd.Environ(), u.env...), env...)
	res, err := adapterkit.RunLogged(ctx, cmd, base+".log")
	stopped := ctx.Err() != nil
	if err != nil && !stopped {
		return adapterkit.Scan{}, err
	}
	if err := u.cleanResults(results); err != nil {
		return adapterkit.Scan{}, err
	}
	s, err := adapterkit.ReadScan(results, t.path, t.name, baseOnly)
	if err != nil {
		return s, err
	}
	if !stopped {
		s.Crashed(t.path, t.name, u.driverEnded(res))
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

// driverEnded is why a driver stopped before its last run.
func (u *campaignUnit) driverEnded(res adapterkit.ExecResult) string {
	output := adapterkit.CapText([]byte(u.withoutCopy(string(res.Output))))
	if res.Code == -1 {
		return "a signal ended Python before the run did: " + output
	}
	return fmt.Sprintf("Python exited %d before the run ended: %s", res.Code, output)
}

// withoutCopy drops the copy's place, which no longer exists when the text is read. A text to be cut
// short must lose it first, or the cut could leave part of a path.
func (u *campaignUnit) withoutCopy(text string) string {
	const sep = string(filepath.Separator)
	return strings.NewReplacer(u.unit+sep, "", u.tree+sep, "", u.tree, ".", u.temp(), "$TMPDIR", u.dir+sep, "").Replace(text)
}
