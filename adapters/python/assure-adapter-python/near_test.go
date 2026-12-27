package main

import (
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/hello-world-bfree/assure/internal/adapterkit"
)

// Discovery reads the targets from a cached coverage map, so that it starts no Python.
func TestDiscoveryMarksTheTargetsNearTheScope(t *testing.T) {
	base := realTempDir(t)
	rapid.Check(t, func(t *rapid.T) {
		root, cache := tempIn(t, base), tempIn(t, base)
		unit := rapid.SampledFrom([]string{".", "svc"}).Draw(t, "unit")
		var scope adapterkit.Scope
		var sources []string
		scopedDirs, paired := map[string]bool{}, map[string]bool{}
		for _, dir := range rapid.SliceOfNDistinct(rapid.SampledFrom([]string{".", "app", "app/sub", "src", "src/x", "src/x/y"}), 1, 2, rapid.ID).Draw(t, "scoped directories") {
			stem := fuzzStemGen.Draw(t, "stem")
			src := path.Join(unit, dir, stem+".py")
			scope, sources = append(scope, adapterkit.ScopeEntry{Path: src}), append(sources, src)
			scopedDirs[path.Dir(src)] = true
			paired[path.Join(unit, "tests", specMirror(dir), "test_"+stem+"_fuzz.py")] = true
			paired[path.Join(unit, "tests", specMirror(dir), stem+"_sensitivity.py")] = true
		}
		want, files := map[string]bool{}, map[string]string{}
		add := func(p string) {
			files[p] = ""
			want[p] = scopedDirs[path.Dir(p)] || paired[p]
		}
		for p := range paired {
			add(p)
			add(path.Join(path.Dir(p), "test_pipeline.py"))
			add(path.Join(path.Dir(p), "test_unscoped_fuzz.py"))
			add(strings.TrimSuffix(p, "_fuzz.py") + ".py")
		}
		for d := range scopedDirs {
			add(path.Join(d, "test_pipeline.py"))
			add(path.Join(d, "below", "test_pipeline.py"))
			add(path.Join(d, "unscoped.py"))
		}
		add(path.Join(unit, "tests", "test_pipeline.py"))
		writeTree(t, root, files)

		var covered []adapterkit.CoveredTarget
		for p := range files {
			covered = append(covered, adapterkit.CoveredTarget{Path: p, Name: "test_holds", Lines: map[string][]int{sources[0]: {1}}})
		}
		if err := adapterkit.WriteCoverage(cache, unit, covered); err != nil {
			t.Fatalf("%v", err)
		}
		u := &campaignUnit{c: runContext{root: root, top: root}, orig: path.Join(root, unit)}
		ready, settled, err := u.discover(t.Context(), adapterkit.CampaignArgs{Scope: scope, CoverageCache: cache}, sources)
		if err != nil || len(settled) > 0 || len(ready) != len(files) {
			t.Fatalf("%d targets ready and %v settled (%v), want all %d ready", len(ready), settled, err, len(files))
		}
		for _, x := range ready {
			if x.near != want[x.path] {
				t.Fatalf("with scope %v, near is %t for %s, want %t: near is in the directory of a scoped file, or the fuzz file or declaration named after a scoped source", scope.Paths(), x.near, x.path, want[x.path])
			}
		}
	})
}

// The unit has no Python, so each target that gets a share ends at once and the shares are the only
// thing decided. A dropped target is the one whose reason names the 5 seconds.
func TestShortCampaignRunsTheNearTargetsFirst(t *testing.T) {
	u := &campaignUnit{mutationTree: mutationTree{dir: t.TempDir(), unit: t.TempDir()}, root: t.TempDir()}
	rapid.Check(t, func(t *rapid.T) {
		marks := rapid.SliceOfN(rapid.Bool(), 2, 10).Filter(func(m []bool) bool {
			return slices.Contains(m, true) && slices.Contains(m, false)
		}).Draw(t, "near")
		var targets []pyTarget
		near := map[string]bool{}
		for i, m := range marks {
			name := "test_" + string(rune('a'+i))
			targets = append(targets, pyTarget{u: u, path: "tests/test_a.py", name: name, foundBy: "coverage", near: m})
			near[name] = m
		}
		fit := rapid.IntRange(1, len(targets)-1).Draw(t, "fit")
		out := adapterkit.EmptyCampaign()
		fuzzAll(t.Context(), adapterkit.CampaignArgs{Seed: rapid.Uint64().Draw(t, "seed")}, targets,
			time.Now().Add(time.Duration(fit)*adapterkit.MinShare+4*time.Second), &out)

		var farRan, nearDropped []string
		ran := 0
		for _, x := range out.Targets {
			dropped := strings.Contains(x.Reason, "less than 5s")
			if !dropped {
				ran++
			}
			switch {
			case dropped && near[x.Name]:
				nearDropped = append(nearDropped, x.Name)
			case !dropped && !near[x.Name]:
				farRan = append(farRan, x.Name)
			}
		}
		if len(out.Targets) != len(targets) || ran == 0 || ran == len(targets) {
			t.Fatalf("%d of %d targets got a share and %d are reported, want a short campaign", ran, len(targets), len(out.Targets))
		}
		if len(farRan) > 0 && len(nearDropped) > 0 {
			t.Fatalf("%v got a share and %v did not; near targets %v go first", farRan, nearDropped, near)
		}
	})
}
