package adapterproto

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/hello-world-bfree/assure/schemas"
)

const CampaignGrace = 60 * time.Second

type CampaignRequest struct {
	Scope         string
	Budget        time.Duration
	Seed          uint64
	Out           string
	Crashers      string
	CoverageCache string
}

type CampaignTarget struct {
	Name          string  `json:"name"`
	Path          string  `json:"path"`
	FoundBy       string  `json:"found_by"`
	Status        string  `json:"status"`
	Reason        string  `json:"reason,omitempty"`
	Seconds       float64 `json:"seconds"`
	Runs          int     `json:"runs"`
	Inputs        *int64  `json:"inputs,omitempty"`
	Kind          string  `json:"kind,omitempty"`
	StepsRun      int     `json:"steps_run,omitempty"`
	StepsDeclared int     `json:"steps_declared,omitempty"`
}

type Crasher struct {
	Target         string `json:"target"`
	Path           string `json:"path"`
	Counterexample string `json:"counterexample"`
	Reproduce      string `json:"reproduce"`
	Reproduced     bool   `json:"reproduced"`
	Seed           string `json:"seed,omitempty"`
	File           string `json:"file,omitempty"`
	Note           string `json:"note,omitempty"`
}

const SensitivityTarget = "sensitivity"

// Measurement is one step of a sensitivity target. Numbers are the decimal text the target gave,
// because a Decimal or a large integer loses digits as a JSON number.
type Measurement struct {
	Target    string                  `json:"target"`
	Path      string                  `json:"path"`
	Point     string                  `json:"point"`
	Input     string                  `json:"input"`
	Step      string                  `json:"step"`
	Direction string                  `json:"direction"`
	Outputs   map[string]OutputChange `json:"outputs,omitempty"`
	Error     string                  `json:"error,omitempty"`
}

type OutputChange struct {
	Base  string `json:"base"`
	Value string `json:"value"`
}

type Campaign struct {
	Targets      []CampaignTarget  `json:"targets"`
	Crashers     []Crasher         `json:"crashers"`
	Measurements []Measurement     `json:"measurements"`
	ToolVersions map[string]string `json:"tool_versions"`
	PinnedBy     map[string]string `json:"pinned_by"`
	Untracked    []string          `json:"untracked,omitempty"`
	Environment  *Environment      `json:"environment,omitempty"`
}

func RunCampaign(ctx context.Context, dir, lang string, req CampaignRequest) (Campaign, error) {
	return runCampaign(ctx, dir, lang, req, req.Budget+CampaignGrace)
}

func runCampaign(ctx context.Context, dir, lang string, req CampaignRequest, timeout time.Duration) (Campaign, error) {
	exe, err := Resolve(lang)
	if err != nil {
		return Campaign{}, err
	}
	name := Executable(lang)
	args := []string{
		"--scope", req.Scope,
		"--budget", req.Budget.String(),
		"--seed", strconv.FormatUint(req.Seed, 10),
		"--out", req.Out,
		"--crashers", req.Crashers,
	}
	if req.CoverageCache != "" {
		args = append(args, "--coverage-cache", req.CoverageCache)
	}
	raw, err := invokeContext(ctx, runGroup, nil, exe, dir, name, "campaign", timeout, maxStdout, args...)
	if err != nil {
		return Campaign{}, err
	}
	var c Campaign
	if err := conform(name, "campaign", schemas.AdapterCampaign, raw, &c); err != nil {
		return Campaign{}, err
	}
	if err := errors.Join(checkPins(c.ToolVersions, c.PinnedBy, c.Untracked), checkCrashers(c), checkMeasurements(c)); err != nil {
		return Campaign{}, &Error{Adapter: name, Sub: "campaign", Err: err}
	}
	return c, nil
}

func checkCrashers(c Campaign) error {
	type id struct{ path, name string }
	ran := map[id]bool{}
	for _, t := range c.Targets {
		k := id{t.Path, t.Name}
		if _, dup := ran[k]; dup {
			return fmt.Errorf("response violates the protocol: /targets: duplicate target %q in %s", t.Name, t.Path)
		}
		ran[k] = t.Status == "ran"
	}
	seen := map[id]bool{}
	for _, cr := range c.Crashers {
		k := id{cr.Path, cr.Target}
		if !ran[k] {
			return fmt.Errorf("response violates the protocol: /crashers: %q in %s is not a target that ran", cr.Target, cr.Path)
		}
		if seen[k] {
			return fmt.Errorf("response violates the protocol: /crashers: more than one crasher for %q in %s", cr.Target, cr.Path)
		}
		seen[k] = true
	}
	return nil
}

func checkMeasurements(c Campaign) error {
	type id struct{ path, name string }
	type step struct {
		id
		point, input, direction string
	}
	violation := func(format string, args ...any) error {
		return fmt.Errorf("response violates the protocol: /measurements: "+format, args...)
	}
	scanned := map[id]bool{}
	for _, t := range c.Targets {
		if t.Kind == SensitivityTarget && t.Status == "ran" {
			scanned[id{t.Path, t.Name}] = true
		}
	}
	steps := map[id]int{}
	seen := map[step]bool{}
	for _, m := range c.Measurements {
		k := id{m.Path, m.Target}
		if !scanned[k] {
			return violation("%q in %s is not a sensitivity target that ran", m.Target, m.Path)
		}
		s := step{k, m.Point, m.Input, m.Direction}
		if seen[s] {
			return violation("%q in %s has two for input %q %s at %q", m.Target, m.Path, m.Input, m.Direction, m.Point)
		}
		seen[s] = true
		steps[k]++
		// The schema's pattern accepts an exponent too large for a float64, which the core ranks on.
		numbers := []string{m.Step}
		for _, o := range m.Outputs {
			numbers = append(numbers, o.Base, o.Value)
		}
		for _, n := range numbers {
			if _, err := strconv.ParseFloat(n, 64); err != nil {
				return violation("%q in %s: %s is not a finite number", m.Target, m.Path, n)
			}
		}
	}
	for _, t := range c.Targets {
		if !scanned[id{t.Path, t.Name}] {
			continue
		}
		if n := steps[id{t.Path, t.Name}]; n != t.StepsRun || n > t.StepsDeclared {
			return violation("%q in %s has %d, but steps_run is %d of %d", t.Name, t.Path, n, t.StepsRun, t.StepsDeclared)
		}
	}
	return nil
}
