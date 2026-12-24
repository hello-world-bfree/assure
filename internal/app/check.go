package app

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hello-world-bfree/assure/internal/adapterproto"
	"github.com/hello-world-bfree/assure/internal/core"
	"github.com/hello-world-bfree/assure/internal/evidence"
)

const (
	RunTimeout      = 150 * time.Second
	EvaluateTimeout = 10 * time.Minute
	AuditTimeout    = 0
	EvidenceDir     = "evidence"
)

type Result struct {
	Lang string
	core.Outcome
	Errs  []error
	Keys  []string
	Flaky []core.TestFailure
}

func (res Result) onlyFlaky() bool {
	return len(res.Flaky) > 0 && len(res.Keys) == 0
}

type Report struct {
	Changed int
	Results []Result
}

func (r Report) Flaky() bool {
	return slices.ContainsFunc(r.Results, func(res Result) bool { return res.Status == core.Fail && len(res.Flaky) > 0 })
}

func (r Report) Blocking() bool {
	for _, res := range r.Results {
		if res.Status == core.Fail {
			return true
		}
	}
	return false
}

func (r Report) Failures() []core.FailureKey {
	var fs []core.FailureKey
	for _, res := range r.Results {
		if res.Status == core.Fail && !res.onlyFlaky() {
			fs = append(fs, core.FailureKey{Objective: res.ID, Lang: res.Lang, Keys: res.Keys})
		}
	}
	return fs
}

func (r Report) OutsideReach() bool {
	for _, res := range r.Results {
		if res.Status == core.Fail && !res.onlyFlaky() && (len(res.Errs) == 0 || slices.ContainsFunc(res.Errs, func(e error) bool { return !core.OutsideReach(e) })) {
			return false
		}
	}
	return true
}

func (r Report) Remedies() []string {
	var out []string
	for _, res := range r.Results {
		if res.Status != core.Fail {
			continue
		}
		if slices.ContainsFunc(res.Errs, func(e error) bool { return errors.Is(e, core.ErrAdapterUnstartable) }) {
			out = append(out, "install "+adapterproto.Executable(res.Lang)+" on PATH, then restart Claude Code")
		}
		if slices.ContainsFunc(res.Errs, func(e error) bool { return errors.Is(e, core.ErrToolEnvironment) }) {
			out = append(out, "install the pinned tools with `assure tools --install-script | sh`, then restart Claude Code")
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func gitBytes(root string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		if ee, ok := errors.AsType[*exec.ExitError](err); ok {
			return nil, fmt.Errorf("git %s: %s", strings.Join(args, " "), strings.TrimSpace(string(ee.Stderr)))
		}
		return nil, fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return out, nil
}

func git(root string, args ...string) ([]string, error) {
	out, err := gitBytes(root, args...)
	if err != nil {
		return nil, err
	}
	var lines []string
	for l := range strings.SplitSeq(string(out), "\n") {
		if l != "" {
			lines = append(lines, l)
		}
	}
	return lines, nil
}

func ChangedFiles(root, ref string) ([]string, error) {
	diff, err := git(root, "diff", "--name-only", "--relative", ref, "--")
	if err != nil {
		return nil, err
	}
	untracked, err := git(root, "ls-files", "--others", "--exclude-standard")
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []string
	for _, p := range append(diff, untracked...) {
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out, nil
}

type job struct {
	lang  string
	obj   core.Objective
	files []core.ChangedFile
	out   string
	scope string
	floor string
}

func floorDetail(lang string, o core.Objective, d adapterproto.Objective) string {
	missing := core.MissingOperators(o.RequiredOperators, d.Operators)
	if len(missing) == 0 {
		return ""
	}
	return fmt.Sprintf("%s does not declare mutation operator classes %s, which %s requires; the tool was not run", adapterproto.Executable(lang), strings.Join(missing, ", "), o.ID)
}

func problem(lang, id string, err error) Result {
	return Result{Lang: lang, ID: id, Status: core.Fail, Details: []string{err.Error()}, Errs: []error{err}}
}

func fastRef(root, ref string) string {
	if ref != "HEAD" {
		return ref
	}
	if _, err := git(root, "rev-parse", "--verify", "-q", "HEAD^{commit}"); err == nil {
		return ref
	}
	if _, err := git(root, "rev-parse", "--is-inside-work-tree"); err != nil {
		return ref
	}
	tree, err := git(root, "hash-object", "-t", "tree", "--stdin")
	if err != nil || len(tree) != 1 {
		return ref
	}
	return tree[0]
}

func FastCheck(m *core.Manifest, ref, label string) Report {
	return check(m, ref, label, func(_ string, o adapterproto.Objective) bool { return o.Fast })
}

func check(m *core.Manifest, ref, label string, keep func(string, adapterproto.Objective) bool) Report {
	ref = fastRef(m.RepoRoot, ref)
	changed, err := ChangedFiles(m.RepoRoot, ref)
	if err != nil {
		return Report{Results: []Result{problem("-", "changed-files", err)}}
	}
	rep := Report{Changed: len(changed)}
	if len(changed) == 0 {
		return rep
	}
	descs, errs := adapterproto.Descriptions(m.RepoRoot, m.StateDir, m.Languages)
	for _, lang := range m.Languages {
		if err := errs[lang]; err != nil {
			rep.Results = append(rep.Results, problem(lang, "describe", err))
		}
	}
	ws, err := core.LoadWaivers(m.ConfigDir)
	if err != nil {
		rep.Results = append(rep.Results, problem("-", "waivers", err))
	}
	date := time.Now().UTC().Format(time.DateOnly)
	jobs, bad := plan(m, descs, changed, filepath.Join(m.StateDir, EvidenceDir, label), keep)
	rep.Results = append(rep.Results, bad...)
	results := make([]Result, len(jobs))
	var wg sync.WaitGroup
	for i, j := range jobs {
		wg.Go(func() {
			ev, _ := collect(m, j, ref, RunTimeout)
			results[i] = Result{Lang: j.lang, Outcome: core.DecideObjective(j.obj, j.files, ev, ws, date), Errs: ev.Errs, Keys: ev.Keys(),
				Flaky: slices.DeleteFunc(slices.Clone(ev.Failing), func(f core.TestFailure) bool { return f.Flaky == 0 })}
		})
	}
	wg.Wait()
	rep.Results = append(rep.Results, results...)
	return rep
}

func plan(m *core.Manifest, descs map[string]adapterproto.Describe, changed []string, outRoot string, keep func(string, adapterproto.Objective) bool) ([]job, []Result) {
	patterns := map[string]core.RolePatterns{}
	for lang, d := range descs {
		patterns[lang] = core.RolePatterns{Claims: d.Claims, Patterns: d.Patterns}
	}
	roles, err := core.NewRoles(patterns)
	if err != nil {
		return nil, []Result{problem("-", "describe", err)}
	}
	files := map[string][]core.ChangedFile{}
	for _, p := range changed {
		for _, lang := range roles.Claimants(p) {
			files[lang] = append(files[lang], m.ChangedFile(p))
		}
	}
	byID := map[string]core.Objective{}
	for _, o := range m.Catalog.Objectives {
		byID[o.ID] = o
	}
	_ = os.RemoveAll(outRoot)
	var jobs []job
	var bad []Result
	for _, lang := range m.Languages {
		if len(files[lang]) == 0 {
			continue
		}
		ids := make([]string, 0, len(descs[lang].Objectives))
		for id, o := range descs[lang].Objectives {
			if keep(id, o) {
				ids = append(ids, id)
			}
		}
		sort.Strings(ids)
		for _, id := range ids {
			o, ok := byID[id]
			if !ok {
				bad = append(bad, problem(lang, id, fmt.Errorf("%s marks %s fast, but catalog %s has no such objective", adapterproto.Executable(lang), id, m.Catalog.Version)))
				continue
			}
			jobs = append(jobs, job{lang: lang, obj: o, files: files[lang], out: filepath.Join(outRoot, lang, id), floor: floorDetail(lang, o, descs[lang].Objectives[id])})
		}
	}
	return jobs, bad
}

func collect(m *core.Manifest, j job, ref string, timeout time.Duration) (core.Evidence, adapterproto.Run) {
	if j.floor != "" {
		return core.Evidence{Problems: []string{j.floor}}, adapterproto.Run{}
	}
	var run adapterproto.Run
	var err error
	if j.scope != "" {
		run, err = adapterproto.RunObjectiveScope(m.RepoRoot, j.lang, j.obj.ID, j.scope, j.out, timeout)
	} else {
		run, err = adapterproto.RunObjective(m.RepoRoot, j.lang, j.obj.ID, ref, j.out, timeout)
	}
	if err != nil {
		return core.Evidence{Problems: []string{err.Error()}, Errs: []error{err}}, adapterproto.Run{}
	}
	if run.Environment != nil {
		err := fmt.Errorf("%s run %s: %w", adapterproto.Executable(j.lang), j.obj.ID, core.ErrToolEnvironment)
		return core.Evidence{Problems: []string{run.Environment.Message}, Errs: []error{err}}, run
	}
	var ev core.Evidence
	found := false
	for _, e := range run.Evidence {
		if e.Type != j.obj.Evidence {
			continue
		}
		found = true
		data, err := os.ReadFile(filepath.Join(j.out, e.Path))
		if err != nil {
			ev.Problems = append(ev.Problems, fmt.Sprintf("%s evidence: %v", e.Type, err))
			continue
		}
		readEvidence(m, e.Type, data, &ev)
	}
	if !found {
		ev.Problems = append(ev.Problems, fmt.Sprintf("%s run %s produced no %s evidence", adapterproto.Executable(j.lang), j.obj.ID, j.obj.Evidence))
	}
	return ev, run
}

func readEvidence(m *core.Manifest, typ string, data []byte, ev *core.Evidence) {
	switch typ {
	case "test.junit":
		j, err := evidence.ParseJUnit(data)
		if err != nil {
			ev.Problems = append(ev.Problems, err.Error())
			return
		}
		for _, f := range j.Failing {
			ev.Failing = append(ev.Failing, core.TestFailure{Name: f.Name, Text: failingText(f), Flaky: f.Flaky})
		}
	case "mutation.report":
		readMutation(m, data, ev)
	case "test.fail_on_base":
		readBaseRun(m, data, ev)
	case "fuzz.run":
		readFuzz(data, ev)
	case "coverage.resolution":
		readCoverage(m, data, ev)
	default:
		ev.Problems = append(ev.Problems, "the fast check cannot read "+typ+" evidence")
	}
}

func readMutation(m *core.Manifest, data []byte, ev *core.Evidence) {
	ms, err := evidence.ParseMutationReport(data)
	if err != nil {
		ev.Problems = append(ev.Problems, err.Error())
		return
	}
	ev.Mutation = true
	for _, x := range ms {
		_, level := m.Resolve(x.Path)
		ev.Mutants = append(ev.Mutants, core.Mutant{Path: x.Path, Level: level, Line: x.Line, Mutator: x.Mutator, Status: x.Status})
	}
}

func readBaseRun(m *core.Manifest, data []byte, ev *core.Evidence) {
	j, err := evidence.ParseJUnit(data)
	if err != nil {
		ev.Problems = append(ev.Problems, err.Error())
		return
	}
	ev.Base = &core.BaseRun{Failed: j.Failures, Passed: j.Passed, Skipped: j.Skips, RequireTest: m.RequireFixTest}
	for _, f := range j.Failing {
		if f.Error {
			ev.Base.Errored = append(ev.Base.Errored, strings.TrimPrefix(failingText(f), "failing test: "))
		}
	}
}

const maxDetails = 20

func (r Report) Render() string {
	var b strings.Builder
	if r.Changed == 0 && len(r.Results) == 0 {
		b.WriteString("no changed files\n")
		return b.String()
	}
	for _, res := range r.Results {
		fmt.Fprintf(&b, "%s\t%s\t%s\n", res.Status, res.ID, res.Lang)
	}
	for _, res := range r.Results {
		if res.Status == core.Pass {
			continue
		}
		fmt.Fprintf(&b, "\n%s (%s): %s\n", res.ID, res.Lang, res.Status)
		details := slices.DeleteFunc(slices.Clone(res.Details), func(d string) bool {
			return slices.ContainsFunc(res.Flaky, func(f core.TestFailure) bool { return f.Text == d })
		})
		for i, d := range details {
			if i == maxDetails {
				fmt.Fprintf(&b, "  … %d more\n", len(details)-maxDetails)
				break
			}
			fmt.Fprintf(&b, "  - %s\n", strings.ReplaceAll(d, "\n", "\n    "))
		}
		if len(res.Flaky) > 0 {
			b.WriteString("  flaky tests (failed, then passed when rerun):\n")
			for _, f := range res.Flaky {
				fmt.Fprintf(&b, "  - %s: passed on rerun %d\n", f.Name, f.Flaky)
			}
		}
	}
	return b.String()
}

func failingText(f evidence.Failure) string {
	s := "failing test: " + f.Name
	if f.Message != "" {
		s += ": " + f.Message
	}
	if text := strings.TrimSpace(f.Text); text != "" {
		s += "\n" + text
	}
	return s
}

func readFuzz(data []byte, ev *core.Evidence) {
	j, err := evidence.ParseJUnit(data)
	if err != nil {
		ev.Problems = append(ev.Problems, err.Error())
		return
	}
	ev.Fuzz = &core.FuzzRun{}
	for _, s := range j.Suites {
		var fs core.FuzzSuite
		for _, p := range s.Properties {
			if p.Name == "assure.source" {
				fs.Sources = append(fs.Sources, p.Value)
			}
		}
		for _, c := range s.Cases {
			fs.Cases = append(fs.Cases, core.FuzzCase{Name: c.Name, Outcome: string(c.Outcome)})
		}
		ev.Fuzz.Suites = append(ev.Fuzz.Suites, fs)
	}
}

func readCoverage(m *core.Manifest, data []byte, ev *core.Evidence) {
	files, err := evidence.ParseLCOV(data)
	if err != nil {
		ev.Problems = append(ev.Problems, err.Error())
		return
	}
	res, err := core.LoadResolutions(m.ConfigDir)
	if err != nil {
		ev.Problems = append(ev.Problems, err.Error())
		return
	}
	ev.Coverage = &core.Coverage{Resolutions: res}
	for _, f := range files {
		cf := core.CoverFile{Path: f.Path, Lines: f.Lines}
		for _, fn := range f.Functions {
			cf.Funcs = append(cf.Funcs, core.CoverFunc{Name: fn.Name, Start: fn.Start, End: fn.End})
		}
		ev.Coverage.Files = append(ev.Coverage.Files, cf)
	}
}
