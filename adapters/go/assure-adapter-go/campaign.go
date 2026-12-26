package main

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/hello-world-bfree/assure/internal/adapterkit"
	"github.com/hello-world-bfree/assure/internal/adapterproto"
)

func runCampaign(ctx context.Context, ca adapterkit.CampaignArgs, tmp string, deadline time.Time) (c adapterproto.Campaign, err error) {
	c = adapterkit.EmptyCampaign()
	root, err := os.Getwd()
	if err != nil {
		return c, err
	}
	root = realPath(root)
	if !onPath("go") {
		c.Environment = &adapterproto.Environment{Message: "go is not on PATH; install the Go toolchain go.mod selects"}
		return c, nil
	}
	if c.ToolVersions["go"], err = adapterkit.ToolOutput(root, "go", "env", "GOVERSION"); err != nil {
		return c, err
	}
	// Test binaries and reproduce commands run in other directories.
	if ca.Crashers, err = filepath.Abs(ca.Crashers); err != nil {
		return c, err
	}
	r, err := newCampaignRun(root, realPath(tmp), ca)
	if err != nil {
		return c, err
	}
	budget, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	found, err := r.discover(budget)
	if err != nil {
		return c, err
	}
	c.Targets = append(c.Targets, found.settled...)
	r.fuzzAll(ctx, budget, found.ready, deadline, &c)
	return c, nil
}

func newCampaignRun(root, tmp string, ca adapterkit.CampaignArgs) (*campaignRun, error) {
	top, err := adapterkit.ToolOutput(root, "git", "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, err
	}
	seed, err := rapidSeed(root)
	if err != nil {
		return nil, err
	}
	top = realPath(top)
	tree := filepath.Join(tmp, "tree")
	if err := adapterkit.WorkTree(top, top, tree); err != nil {
		return nil, err
	}
	r := &campaignRun{args: ca, tmp: tmp, seed: seed, root: filepath.Join(tree, filepath.FromSlash(adapterkit.RelSlash(top, root)))}
	for _, d := range []string{"bin", "t"} {
		if err := os.MkdirAll(filepath.Join(tmp, d), 0o755); err != nil {
			return nil, err
		}
	}
	return r, nil
}
