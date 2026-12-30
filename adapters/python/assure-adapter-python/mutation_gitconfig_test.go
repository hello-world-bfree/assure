package main

import (
	"slices"
	"testing"
)

func TestMutationTargetsDoNotDependOnTheUsersGitConfig(t *testing.T) {
	settings := map[string][2]string{
		"inter-hunk context": {"diff.interHunkContext", "5"},
		"context":            {"diff.context", "5"},
		"color":              {"color.ui", "always"},
		"textconv":           {"diff.up.textconv", "sed p"},
	}
	for name, kv := range settings {
		t.Run(name, func(t *testing.T) {
			top := gitRepo(t, map[string]string{
				".gitattributes": "*.py diff=up\n",
				"mod.py":         "a = 1\nb = 2\nc = 3\nd = 4\ne = 5\nf = 6\n",
			})
			git(t, top, "add", "-A")
			git(t, top, "commit", "-q", "-m", "base")
			writeTree(t, top, map[string]string{"mod.py": "a = 1\nb = 20\nc = 3\nd = 4\ne = 50\nf = 6\n"})
			git(t, top, "config", kv[0], kv[1])
			got, err := mutationTargets(runContext{root: top, top: top, ref: "HEAD", sel: map[string][]string{top: {"mod.py"}}}, top)
			if want := [][2]int{{2, 2}, {5, 5}}; err != nil || len(got) != 1 || !slices.Equal(got[0].ranges, want) {
				t.Fatalf("with %s=%s: got %+v, %v; want one target with ranges %v, because a wider range mutates lines the change did not touch", kv[0], kv[1], got, err, want)
			}
		})
	}
}
