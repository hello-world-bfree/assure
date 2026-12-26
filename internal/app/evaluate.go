package app

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/hello-world-bfree/assure/internal/adapterproto"
	"github.com/hello-world-bfree/assure/internal/core"
	"github.com/hello-world-bfree/assure/schemas"
)

const ReportFile = "report.json"

type ChangedFrom struct {
	Ref string `json:"ref"`
	SHA string `json:"sha"`
}

type Entry struct {
	Objective   string            `json:"objective"`
	Language    string            `json:"language,omitempty"`
	Status      core.Status       `json:"status"`
	Details     []string          `json:"details"`
	Waivers     []core.Waiver     `json:"waivers"`
	Resolutions []core.Resolution `json:"resolutions,omitempty"`
}

type EvalReport struct {
	Version              int                          `json:"version"`
	Commit               string                       `json:"commit"`
	ChangedFrom          ChangedFrom                  `json:"changed_from"`
	Date                 string                       `json:"date"`
	Catalog              string                       `json:"catalog"`
	ChangedFiles         int                          `json:"changed_files"`
	ToolVersions         map[string]map[string]string `json:"tool_versions"`
	PinnedBy             map[string]map[string]string `json:"pinned_by"`
	UntrackedPins        map[string][]string          `json:"untracked_pins"`
	Problems             []string                     `json:"problems"`
	ExpiredWaivers       []core.Waiver                `json:"expired_waivers"`
	RemovableResolutions []core.Resolution            `json:"removable_resolutions"`
	Objectives           []Entry                      `json:"objectives"`
}

func (r EvalReport) Blocking() bool {
	return len(r.Problems) > 0 || len(r.ExpiredWaivers) > 0 ||
		slices.ContainsFunc(r.Objectives, func(e Entry) bool { return e.Status == core.Fail })
}

func orEmpty[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func (r EvalReport) Marshal() ([]byte, error) {
	r.Problems = orEmpty(r.Problems)
	r.ExpiredWaivers = orEmpty(r.ExpiredWaivers)
	r.RemovableResolutions = orEmpty(r.RemovableResolutions)
	r.Objectives = slices.Clone(orEmpty(r.Objectives))
	for i := range r.Objectives {
		r.Objectives[i].Details = orEmpty(r.Objectives[i].Details)
		r.Objectives[i].Waivers = orEmpty(r.Objectives[i].Waivers)
	}
	if r.ToolVersions == nil {
		r.ToolVersions = map[string]map[string]string{}
	}
	if r.PinnedBy == nil {
		r.PinnedBy = map[string]map[string]string{}
	}
	if r.UntrackedPins == nil {
		r.UntrackedPins = map[string][]string{}
	}
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return nil, err
	}
	data = append(data, '\n')
	vs, err := schemas.Validate(schemas.Report, data)
	if err == nil && len(vs) > 0 {
		msgs := make([]string, len(vs))
		for i, v := range vs {
			msgs[i] = v.String()
		}
		err = errors.New(strings.Join(msgs, "; "))
	}
	if err != nil {
		return nil, fmt.Errorf("report violates report.schema.json: %w", err)
	}
	return data, nil
}

func revParse(root, ref string) (string, error) {
	out, err := git(root, "rev-parse", "--verify", ref+"^{}")
	if err != nil {
		return "", err
	}
	return out[0], nil
}

func MergeBase(root, ref string) (string, error) {
	var out []string
	// Resolving the ref first keeps git merge-base from reading one like --octopus as an option.
	commit, err := revParse(root, ref)
	if err == nil {
		out, err = git(root, "merge-base", "HEAD", commit)
	}
	if err != nil || len(out) == 0 {
		return "", fmt.Errorf("no merge base of HEAD and %s; git fetch %s first, or check out with fetch-depth: 0 in CI", ref, ref)
	}
	return out[0], nil
}

type evalResult struct {
	entry Entry
	ev    core.Evidence
	run   adapterproto.Run
}

func Evaluate(m *core.Manifest, ref, date string) (EvalReport, error) {
	ws, err := core.LoadWaivers(m.ConfigDir)
	if err != nil {
		return EvalReport{}, err
	}
	head, err := revParse(m.RepoRoot, "HEAD")
	if err != nil {
		return EvalReport{}, err
	}
	base, err := revParse(m.RepoRoot, ref)
	if err != nil {
		return EvalReport{}, err
	}
	rep := EvalReport{
		Commit:         head,
		ChangedFrom:    ChangedFrom{Ref: ref, SHA: base},
		Date:           date,
		Catalog:        m.Catalog.Version,
		ToolVersions:   map[string]map[string]string{},
		PinnedBy:       map[string]map[string]string{},
		UntrackedPins:  map[string][]string{},
		ExpiredWaivers: core.Expired(ws, date),
	}
	slices.SortFunc(rep.ExpiredWaivers, func(a, b core.Waiver) int {
		return cmp.Or(cmp.Compare(a.Objective, b.Objective), cmp.Compare(a.Scope, b.Scope), cmp.Compare(a.Expires, b.Expires))
	})
	changed, err := ChangedFiles(m.RepoRoot, ref)
	if err != nil {
		rep.Problems = append(rep.Problems, err.Error())
		return rep, nil
	}
	rep.ChangedFiles = len(changed)
	if len(changed) == 0 {
		return rep, nil
	}
	fix, err := FixCommit(m.RepoRoot, ref)
	if err != nil {
		rep.Problems = append(rep.Problems, err.Error())
	}
	jobs, rest := planEvaluate(m, changed, fix, &rep)
	if err := annotate(m.RepoRoot, ref, jobs); err != nil {
		rep.Problems = append(rep.Problems, err.Error())
	}
	results := make([]evalResult, len(jobs))
	var wg sync.WaitGroup
	for i, j := range jobs {
		wg.Go(func() {
			ev, run := collect(m, j, ref, EvaluateTimeout)
			out := core.DecideObjective(j.obj, j.files, ev, ws, date)
			results[i] = evalResult{entry: entryOf(j.lang, out), ev: ev, run: run}
		})
	}
	wg.Wait()
	rep.fold(jobs, results)
	rep.decideUnlisted(rest, allChanged(m, changed, fix), ws, date)
	slices.SortFunc(rep.Objectives, func(a, b Entry) int {
		return cmp.Or(cmp.Compare(a.Objective, b.Objective), cmp.Compare(a.Language, b.Language))
	})
	rep.RemovableResolutions = removableResolutions(m.RepoRoot, m.ConfigDir, results, &rep)
	return rep, nil
}

func (rep *EvalReport) decideUnlisted(rest []core.Objective, changed []core.ChangedFile, ws []core.Waiver, date string) {
	for _, o := range rest {
		ev := core.Evidence{Problems: []string{"no adapter lists " + o.ID}}
		rep.Objectives = append(rep.Objectives, entryOf("", core.DecideObjective(o, changed, ev, ws, date)))
	}
}

func (rep *EvalReport) fold(jobs []job, results []evalResult) {
	for i, res := range results {
		rep.Objectives = append(rep.Objectives, res.entry)
		mergeInto(rep.ToolVersions, jobs[i].lang, res.run.ToolVersions)
		mergeInto(rep.PinnedBy, jobs[i].lang, res.run.PinnedBy)
		if len(res.run.Untracked) > 0 {
			lang := jobs[i].lang
			rep.UntrackedPins[lang] = slices.Compact(slices.Sorted(slices.Values(slices.Concat(rep.UntrackedPins[lang], res.run.Untracked))))
		}
	}
}

func mergeInto(dst map[string]map[string]string, lang string, src map[string]string) {
	if len(src) == 0 {
		return
	}
	if dst[lang] == nil {
		dst[lang] = map[string]string{}
	}
	maps.Copy(dst[lang], src)
}

func entryOf(lang string, o core.Outcome) Entry {
	return Entry{Objective: o.ID, Language: lang, Status: o.Status, Details: o.Details, Waivers: o.Waivers, Resolutions: o.Resolutions}
}

func allChanged(m *core.Manifest, changed []string, fix bool) []core.ChangedFile {
	out := make([]core.ChangedFile, len(changed))
	for i, p := range changed {
		out[i] = m.ChangedFile(p)
		out[i].Fix = fix
	}
	return out
}

var fixSubject = regexp.MustCompile(`(?i)^fix(\([^()\r\n]+\))?!?: `)

func FixCommit(root, ref string) (bool, error) {
	subjects, err := git(root, "log", "--format=%s", ref+"..HEAD")
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(subjects, fixSubject.MatchString), nil
}

func planEvaluate(m *core.Manifest, changed []string, fix bool, rep *EvalReport) (jobs []job, unlisted []core.Objective) {
	descs, errs := adapterproto.Descriptions(m.RepoRoot, m.StateDir, m.Languages)
	for _, lang := range m.Languages {
		if err := errs[lang]; err != nil {
			rep.Problems = append(rep.Problems, err.Error())
		}
	}
	patterns := map[string]core.RolePatterns{}
	for lang, d := range descs {
		patterns[lang] = core.RolePatterns{Claims: d.Claims, Patterns: d.Patterns}
	}
	roles, err := core.NewRoles(patterns)
	if err != nil {
		rep.Problems = append(rep.Problems, err.Error())
	}
	files := map[string][]core.ChangedFile{}
	for _, p := range changed {
		for _, lang := range roles.Claimants(p) {
			f := m.ChangedFile(p)
			f.Fix = fix
			files[lang] = append(files[lang], f)
		}
	}
	byID := map[string]core.Objective{}
	for _, o := range m.Catalog.Objectives {
		byID[o.ID] = o
	}
	outRoot := filepath.Join(m.StateDir, EvidenceDir, "evaluate")
	_ = os.RemoveAll(outRoot)
	listed := map[string]bool{}
	for _, lang := range m.Languages {
		for _, id := range slices.Sorted(maps.Keys(descs[lang].Objectives)) {
			o, ok := adapterObjective(m, byID, lang, id, rep)
			if !ok {
				continue
			}
			listed[id] = true
			if !core.Applicable(o, files[lang]) {
				continue
			}
			jobs = append(jobs, job{lang: lang, obj: o, files: files[lang], out: filepath.Join(outRoot, lang, id), floor: floorDetail(lang, o, descs[lang].Objectives[id])})
		}
	}
	for _, o := range m.Catalog.Objectives {
		if !listed[o.ID] && core.Applicable(o, allChanged(m, changed, fix)) {
			unlisted = append(unlisted, o)
		}
	}
	return jobs, unlisted
}

func annotate(root, ref string, jobs []job) error {
	lines, err := AddedLines(root, ref)
	if err != nil {
		return err
	}
	var errs []error
	roles := map[string]map[string]core.Role{}
	for i, j := range jobs {
		if roles[j.lang] == nil {
			r, err := classifyExisting(root, j.lang, j.files)
			if err != nil {
				errs = append(errs, err)
			}
			roles[j.lang] = r
		}
		files := slices.Clone(j.files)
		for k := range files {
			files[k].Lines = lines[files[k].Path]
			files[k].Role = roles[j.lang][files[k].Path]
		}
		jobs[i].files = files
	}
	return errors.Join(errs...)
}

func classifyExisting(root, lang string, fs []core.ChangedFile) (map[string]core.Role, error) {
	var paths []string
	for _, f := range fs {
		ok, err := exists(root, f.Path)
		if err != nil {
			return nil, err
		}
		if ok {
			paths = append(paths, f.Path)
		}
	}
	classified, err := adapterproto.Classify(root, lang, paths)
	if err != nil {
		return nil, err
	}
	roles := map[string]core.Role{}
	for _, c := range classified {
		roles[c.Path] = core.Role(c.Role)
	}
	return roles, nil
}

func removableResolutions(repoRoot, configDir string, results []evalResult, rep *EvalReport) []core.Resolution {
	res, err := core.LoadResolutions(configDir)
	if err != nil {
		rep.Problems = append(rep.Problems, err.Error())
		return nil
	}
	var out []core.Resolution
	for _, r := range results {
		if r.ev.Coverage != nil {
			out = append(out, core.RemovableResolutions(*r.ev.Coverage)...)
		}
	}
	for _, r := range res {
		ok, err := exists(repoRoot, r.Path)
		if err != nil {
			rep.Problems = append(rep.Problems, err.Error())
		}
		if !ok && err == nil {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b core.Resolution) int {
		return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Function, b.Function))
	})
	return slices.Compact(out)
}

func adapterObjective(m *core.Manifest, byID map[string]core.Objective, lang, id string, rep *EvalReport) (core.Objective, bool) {
	o, ok := byID[id]
	if !ok {
		rep.Problems = append(rep.Problems, fmt.Sprintf("%s lists %s, but catalog %s has no such objective", adapterproto.Executable(lang), id, m.Catalog.Version))
	}
	return o, ok
}
