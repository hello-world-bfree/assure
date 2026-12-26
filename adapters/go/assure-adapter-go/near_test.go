package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hello-world-bfree/assure/internal/adapterkit"
)

// Every test binary here fails as it starts, so a target that gets a share ends at once and the
// shares are the only thing decided. The near targets are few and listed last, so a choice that ignores
// the scope rarely gives all of them a share.
func TestShortCampaignRunsTheTargetsBesideTheScopeFirst(t *testing.T) {
	t.Parallel()
	files := map[string]string{"go.mod": "module example.com/m\n\ngo 1.26\n"}
	var targets []goTarget
	near := map[string]bool{}
	for _, d := range []struct {
		dir   string
		count int
	}{{"", 13}, {"a/b/", 13}, {"c/", 12}, {"a/", 3}} {
		files[d.dir+"x_test.go"] = "package x\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(*testing.M) { os.Exit(1) }\n"
		for range d.count {
			x := goTarget{path: d.dir + "x_test.go", name: fmt.Sprintf("Test%d", len(targets))}
			near[x.name] = d.dir == "a/"
			targets = append(targets, x)
		}
	}
	tmp, root := t.TempDir(), t.TempDir()
	writeFiles(t, root, files)
	for _, d := range []string{"bin", "t"} {
		if err := os.Mkdir(filepath.Join(tmp, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r := &campaignRun{root: realPath(root), tmp: tmp, args: adapterkit.CampaignArgs{Seed: 1, Crashers: t.TempDir(), Scope: adapterkit.Scope{{Path: "a/x.go"}}}}
	out := adapterkit.EmptyCampaign()
	// Building the four binaries uses up part of the time, and how much varies.
	r.fuzzAll(t.Context(), t.Context(), targets, time.Now().Add(30*time.Second), &out)

	var farRan, nearRan, nearDropped []string
	for _, x := range out.Targets {
		dropped := strings.Contains(x.Reason, "less than 5s")
		switch {
		case dropped && near[x.Name]:
			nearDropped = append(nearDropped, x.Name)
		case !dropped && near[x.Name]:
			nearRan = append(nearRan, x.Name)
		case !dropped:
			farRan = append(farRan, x.Name)
		}
	}
	if len(out.Targets) != len(targets) || len(nearRan) == 0 {
		t.Fatalf("%d of %d targets are reported, and %v beside the scope got a share", len(out.Targets), len(targets), nearRan)
	}
	if len(farRan) > 0 && len(nearDropped) > 0 {
		t.Fatalf("%v got a share and %v did not; targets beside a scoped file go first", farRan, nearDropped)
	}
}
