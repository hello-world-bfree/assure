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
	Name    string  `json:"name"`
	Path    string  `json:"path"`
	FoundBy string  `json:"found_by"`
	Status  string  `json:"status"`
	Reason  string  `json:"reason,omitempty"`
	Seconds float64 `json:"seconds"`
	Runs    int     `json:"runs"`
	Inputs  *int64  `json:"inputs,omitempty"`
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

type Campaign struct {
	Targets      []CampaignTarget  `json:"targets"`
	Crashers     []Crasher         `json:"crashers"`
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
	raw, err := invokeContext(ctx, runGroup, exe, dir, name, "campaign", timeout, maxStdout, args...)
	if err != nil {
		return Campaign{}, err
	}
	var c Campaign
	if err := conform(name, "campaign", schemas.AdapterCampaign, raw, &c); err != nil {
		return Campaign{}, err
	}
	if err := errors.Join(checkPins(c.ToolVersions, c.PinnedBy, c.Untracked), checkCrashers(c)); err != nil {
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
