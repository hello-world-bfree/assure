package main

import (
	"slices"
	"testing"
)

func TestMutateEntriesDoNotDependOnTheUsersGitConfig(t *testing.T) {
	settings := map[string][2]string{
		"inter-hunk context": {"diff.interHunkContext", "5"},
		"context":            {"diff.context", "5"},
		"color":              {"color.ui", "always"},
		"textconv":           {"diff.up.textconv", "sed p"},
	}
	for name, kv := range settings {
		t.Run(name, func(t *testing.T) {
			top := gitRepo(t, map[string]string{
				".gitattributes": "*.ts diff=up\n",
				"mod.ts":         "a = 1\nb = 2\nc = 3\nd = 4\ne = 5\nf = 6\n",
			})
			git(t, top, "add", "-A")
			git(t, top, "commit", "-q", "-m", "base")
			writeTree(t, top, map[string]string{"mod.ts": "a = 1\nb = 20\nc = 3\nd = 4\ne = 50\nf = 6\n"})
			git(t, top, "config", kv[0], kv[1])
			got, err := mutateEntries(runContext{root: top, ref: "HEAD", sel: map[string][]string{top: {"mod.ts"}}}, top)
			if want := []string{"mod.ts:2-2", "mod.ts:5-5"}; err != nil || !slices.Equal(got, want) {
				t.Fatalf("with %s=%s: got %q, %v; want %q, because a wider range mutates lines the change did not touch", kv[0], kv[1], got, err, want)
			}
		})
	}
}
