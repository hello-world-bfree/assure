package main

import (
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/hello-world-bfree/assure/internal/adapterkit"
)

// The unit has no vitest, so each target that gets a share ends at once and the shares are the only
// thing decided. A dropped target is the one whose reason names the 5 seconds.
func TestShortCampaignRunsTheTargetsBesideTheScopeFirst(t *testing.T) {
	u := &campaignUnit{dir: t.TempDir(), root: t.TempDir()}
	dirs := []string{"", "src/", "src/deep/", "tests/"}
	rapid.Check(t, func(t *rapid.T) {
		order := rapid.Permutation(dirs).Draw(t, "directories")
		scoped := order[:rapid.IntRange(1, len(order)-1).Draw(t, "scoped")]
		var scope adapterkit.Scope
		for _, d := range scoped {
			scope = append(scope, adapterkit.ScopeEntry{Path: d + "a.ts"})
		}
		var all []tsTarget
		near := map[string]bool{}
		for _, d := range dirs {
			for _, name := range []string{"a.fuzz.test.ts", "b.test.ts"} {
				all = append(all, tsTarget{u: u, path: d + name, foundBy: "coverage"})
				near[d+name] = slices.Contains(scoped, d)
			}
		}
		targets := rapid.Permutation(all).Draw(t, "targets")
		fit := rapid.IntRange(1, len(targets)-1).Draw(t, "fit")
		out := adapterkit.EmptyCampaign()
		ca := adapterkit.CampaignArgs{Scope: scope, Seed: rapid.Uint64().Draw(t, "seed")}
		fuzzAll(t.Context(), ca, targets, time.Now().Add(time.Duration(fit)*adapterkit.MinShare+4*time.Second), &out)

		var farRan, nearDropped []string
		ran := 0
		for _, x := range out.Targets {
			dropped := strings.Contains(x.Reason, "less than 5s")
			if !dropped {
				ran++
			}
			switch {
			case dropped && near[x.Path]:
				nearDropped = append(nearDropped, x.Path)
			case !dropped && !near[x.Path]:
				farRan = append(farRan, x.Path)
			}
		}
		if len(out.Targets) != len(targets) || ran == 0 || ran == len(targets) {
			t.Fatalf("%d of %d targets got a share and %d are reported, want a short campaign", ran, len(targets), len(out.Targets))
		}
		if len(farRan) > 0 && len(nearDropped) > 0 {
			t.Fatalf("with scope %v, %v got a share and %v did not; targets beside a scoped file go first", scope.Paths(), farRan, nearDropped)
		}
	})
}
