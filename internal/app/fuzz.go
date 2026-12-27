package app

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hello-world-bfree/assure/internal/adapterproto"
	"github.com/hello-world-bfree/assure/internal/core"
)

const (
	FuzzDir         = "fuzz"
	fuzzOut         = "out"
	fuzzCrashers    = "crashers"
	fuzzCoverage    = "coverage"
	fuzzFailing     = "failing"
	auditKindCrash  = "crasher"
	fuzzInterrupted = "the campaign was interrupted"
)

type FuzzRequest struct {
	Args   []string
	Scope  []ScopeFile
	Budget time.Duration
	// Start is when the command started: resolving the scope counts against the budget.
	Start time.Time
	// Expected lists the sensitivity changes a human approved.
	Expected []core.ExpectedChange
	// Started, if set, is called before each language's campaign with the time it gets.
	Started func(lang string, share time.Duration)
}

type FuzzLanguage struct {
	Lang         string
	Targets      []adapterproto.CampaignTarget
	Crashers     []adapterproto.Crasher
	Measurements []adapterproto.Measurement
	Elapsed      time.Duration
	// Reason is why the language was not fuzzed, or empty.
	Reason string
}

type FuzzResult struct {
	Languages []FuzzLanguage
	Findings  []AuditFinding
	// Stale lists the expected changes that a completed scan did not produce.
	Stale []core.ExpectedChange
}

type FuzzCampaign struct {
	BudgetSeconds float64                                  `json:"budget_seconds"`
	Seed          string                                   `json:"seed"`
	Targets       map[string][]adapterproto.CampaignTarget `json:"targets"`
}

func FuzzFindingsPath(stateDir string) string {
	return filepath.Join(stateDir, FuzzDir, auditFindingsFile)
}

func FuzzCrashersDir(stateDir string) string {
	return filepath.Join(stateDir, FuzzDir, fuzzCrashers)
}

type fuzzRun struct {
	m        *core.Manifest
	req      FuzzRequest
	commit   string
	seed     uint64
	deadline time.Time
	files    map[string][]ScopeFile
	findings AuditFindings
	drafts   []draftFinding
}

// Fuzz runs one language after another, since Go fuzzing alone uses every core. It returns an error
// only when it has no findings to write; a language that could not be fuzzed carries its reason.
func Fuzz(ctx context.Context, m *core.Manifest, req FuzzRequest) (FuzzResult, error) {
	r, err := newFuzzRun(m, req)
	if err != nil {
		return FuzzResult{}, err
	}
	langs := slices.Sorted(maps.Keys(r.files))
	reasons := unfuzzable(m, langs)
	left := len(langs) - len(reasons)
	var res FuzzResult
	fuzzed := false
	for _, lang := range langs {
		fl := FuzzLanguage{Lang: lang, Reason: reasons[lang]}
		if fl.Reason == "" {
			fl = r.fuzz(ctx, lang, time.Until(r.deadline)/time.Duration(left))
			left--
		}
		fuzzed = fuzzed || fl.Reason == ""
		res.Stale = append(res.Stale, r.record(fl)...)
		res.Languages = append(res.Languages, fl)
	}
	if ctx.Err() != nil && !fuzzed {
		// The last campaign's findings are worth more than an empty file.
		return FuzzResult{}, errors.New(fuzzInterrupted + " before any language finished")
	}
	r.findings.Findings = finalizeFindings(r.drafts)
	res.Findings = r.findings.Findings
	data, err := r.findings.Marshal()
	if err != nil {
		return FuzzResult{}, err
	}
	return res, os.WriteFile(FuzzFindingsPath(m.StateDir), data, 0o644)
}

func newFuzzRun(m *core.Manifest, req FuzzRequest) (*fuzzRun, error) {
	commit, err := revParse(m.RepoRoot, "HEAD")
	if err != nil {
		return nil, err
	}
	status, err := treeStatus(m)
	if err != nil {
		return nil, err
	}
	var seed [8]byte
	if _, err := rand.Read(seed[:]); err != nil {
		return nil, err
	}
	out := filepath.Join(m.StateDir, FuzzDir, fuzzOut)
	if err := os.RemoveAll(out); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return nil, err
	}
	// Without this, a repository that does not ignore the state directory would count these files
	// as changed, and a campaign would alter the next evaluation.
	if err := os.WriteFile(filepath.Join(m.StateDir, FuzzDir, ".gitignore"), []byte("*\n"), 0o644); err != nil {
		return nil, err
	}
	r := &fuzzRun{
		m: m, req: req, commit: commit, seed: binary.BigEndian.Uint64(seed[:]),
		deadline: req.Start.Add(req.Budget), files: map[string][]ScopeFile{},
	}
	for _, f := range req.Scope {
		r.files[f.Lang] = append(r.files[f.Lang], f)
	}
	r.findings = AuditFindings{
		Commit: commit, Dirty: len(status) > 0, Scope: req.Args, ToolVersions: map[string]map[string]string{},
		Campaign: &FuzzCampaign{
			BudgetSeconds: req.Budget.Seconds(), Seed: strconv.FormatUint(r.seed, 10),
			Targets: map[string][]adapterproto.CampaignTarget{},
		},
	}
	return r, nil
}

func unfuzzable(m *core.Manifest, langs []string) map[string]string {
	descs, errs := adapterproto.Descriptions(m.RepoRoot, m.StateDir, langs)
	reasons := map[string]string{}
	for _, lang := range langs {
		if err := errs[lang]; err != nil {
			reasons[lang] = err.Error()
		} else if !descs[lang].Campaign {
			reasons[lang] = adapterproto.Executable(lang) + " does not support campaigns"
		}
	}
	return reasons
}

func (r *fuzzRun) fuzz(ctx context.Context, lang string, share time.Duration) FuzzLanguage {
	fl := FuzzLanguage{Lang: lang}
	if ctx.Err() != nil {
		fl.Reason = fuzzInterrupted
		return fl
	}
	if share <= 0 {
		fl.Reason = fmt.Sprintf("the budget of %s ran out before this language started", r.req.Budget)
		return fl
	}
	if r.req.Started != nil {
		r.req.Started(lang, share)
	}
	start := time.Now()
	c, err := r.campaign(ctx, lang, share)
	fl.Elapsed = time.Since(start)
	switch {
	case err != nil:
		fl.Reason = err.Error()
	case c.Environment != nil:
		fl.Reason = c.Environment.Message
	default:
		fl.Targets, fl.Crashers, fl.Measurements = c.Targets, c.Crashers, c.Measurements
	}
	mergeInto(r.findings.ToolVersions, lang, c.ToolVersions)
	return fl
}

func (r *fuzzRun) campaign(ctx context.Context, lang string, share time.Duration) (adapterproto.Campaign, error) {
	dir := filepath.Join(r.m.StateDir, FuzzDir)
	out := filepath.Join(dir, fuzzOut, lang)
	scope, err := writeAuditScope(out, r.files[lang])
	if err != nil {
		return adapterproto.Campaign{}, err
	}
	cache, err := r.coverageCache(lang)
	if err != nil {
		return adapterproto.Campaign{}, err
	}
	c, err := adapterproto.RunCampaign(ctx, r.m.RepoRoot, lang, adapterproto.CampaignRequest{
		Scope: scope, Budget: share, Seed: r.seed, Out: out,
		Crashers: filepath.Join(dir, fuzzCrashers, lang), CoverageCache: cache,
	})
	// The adapter copies the tree after the check in coverageCache, so an edit made since may be in
	// the copy it measured.
	if cache != "" && !r.pristine() {
		err = errors.Join(err, os.RemoveAll(cache))
	}
	return c, err
}

// coverageCache returns the directory for this commit's discovery coverage, or "" when the code
// that will run is not the commit's.
func (r *fuzzRun) coverageCache(lang string) (string, error) {
	if !r.pristine() {
		return "", nil
	}
	sum, err := adapterproto.ExecutableSHA256(lang)
	if err != nil {
		return "", err
	}
	root := filepath.Join(r.m.StateDir, FuzzDir, fuzzCoverage)
	entries, err := os.ReadDir(root)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	for _, e := range entries {
		if e.Name() == r.commit {
			continue
		}
		if err := os.RemoveAll(filepath.Join(root, e.Name())); err != nil {
			return "", err
		}
	}
	return filepath.Join(root, r.commit, sum), nil
}

func (r *fuzzRun) pristine() bool {
	head, err := revParse(r.m.RepoRoot, "HEAD")
	if err != nil || head != r.commit {
		return false
	}
	status, err := treeStatus(r.m)
	return err == nil && len(status) == 0
}

// treeStatus covers the whole repository, not only the manifest root, because an adapter copies all
// of it: a Go module can replace another one outside the root.
func treeStatus(m *core.Manifest) ([]string, error) {
	args := []string{"status", "--porcelain", "--untracked-files=normal", "--", ":/"}
	if rel, ok := m.Rel(m.StateDir); ok {
		args = append(args, ":(exclude)"+rel)
	}
	return git(m.RepoRoot, args...)
}

// record adds the language to the findings and returns its stale expected changes.
func (r *fuzzRun) record(fl FuzzLanguage) []core.ExpectedChange {
	if fl.Reason != "" {
		r.findings.Unaudited = append(r.findings.Unaudited, AuditUnaudited{Language: fl.Lang, Message: notAuditedReason(fl.Lang, []string{fl.Reason})})
		return nil
	}
	r.findings.Campaign.Targets[fl.Lang] = orEmpty(fl.Targets)
	for _, t := range fl.Targets {
		if t.Status != fuzzFailing {
			continue
		}
		fails, skipped := "with its fixed seed", "it was not fuzzed"
		if t.Kind == adapterproto.SensitivityTarget {
			fails, skipped = "at a base point", "its inputs were not stepped"
		}
		r.drafts = append(r.drafts, draftFinding{
			AuditFinding: AuditFinding{
				Kind: auditKindRed, Language: fl.Lang,
				Detail: fmt.Sprintf("%s in %s fails %s, in a copy of the work tree without ignored files, so %s: %s", t.Name, t.Path, fails, skipped, t.Reason),
			},
			content: t.Path + "\x00" + t.Name,
		})
	}
	for _, c := range fl.Crashers {
		f := AuditFinding{
			Kind: auditKindCrash, Language: fl.Lang, Path: c.Path, Detail: crasherDetail(c),
			Target: c.Target, Reproduce: c.Reproduce,
		}
		if c.File != "" {
			f.InputFile = filepath.Join(FuzzCrashersDir(r.m.StateDir), fl.Lang, filepath.FromSlash(c.File))
		}
		r.drafts = append(r.drafts, draftFinding{AuditFinding: f, content: c.Target + "\x00" + c.Counterexample})
	}
	steps := sensitivitySteps(fl.Measurements)
	for _, c := range core.RankSensitivity(steps, r.req.Expected) {
		r.drafts = append(r.drafts, sensitivityFinding(fl.Lang, c))
	}
	return core.StaleExpected(steps, r.req.Expected, completedScans(fl.Targets))
}

func crasherDetail(c adapterproto.Crasher) string {
	parts := []string{c.Counterexample}
	if !c.Reproduced {
		parts = append(parts, "The failure did not recur on replay.")
	}
	if c.Note != "" {
		parts = append(parts, c.Note)
	}
	if c.Seed != "" {
		parts = append(parts, "Seed: "+c.Seed)
	}
	return strings.Join(parts, "\n")
}

// SavedCrashers counts the failing inputs that this and earlier campaigns saved.
func SavedCrashers(stateDir string) (int, error) {
	root := FuzzCrashersDir(stateDir)
	langs, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	n := 0
	for _, l := range langs {
		if !l.IsDir() {
			continue
		}
		saved, err := os.ReadDir(filepath.Join(root, l.Name()))
		if err != nil {
			return 0, err
		}
		for _, s := range saved {
			if s.IsDir() {
				n++
			}
		}
	}
	return n, nil
}
