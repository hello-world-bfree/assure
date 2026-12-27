package main

import (
	"path/filepath"
	"slices"
	"testing"
)

func TestToolsListsEveryProjectBelowTheRoot(t *testing.T) {
	top := gitRepo(t, map[string]string{
		"go.mod": "", "web/package.json": "{}", "web/package-lock.json": "{}", "docs/package.json": "{}", "docs/pnpm-lock.yaml": "",
		"fixtures/package.json": "{}",
	}, "web/package-lock.json", "docs/pnpm-lock.yaml")
	installAll(t, filepath.Join(top, "web"))
	resp := toolsResponseOf(t, top)
	var want []toolEntry
	for _, n := range specToolNames {
		want = append(want,
			toolEntry{Name: n, PinnedBy: "docs/pnpm-lock.yaml", Install: "(cd ./docs && pnpm install --frozen-lockfile)"},
			toolEntry{Name: n, Version: specRanges[n][0], PinnedBy: "web/package-lock.json", Install: "(cd ./web && npm ci)"})
	}
	if resp.Environment != nil || !slices.Equal(resp.Tools, want) {
		t.Fatalf("got %+v\nwant %+v\neach project's tools, installed in its own directory", resp, want)
	}
}

func TestToolsProjectsSharingALockfileAreListedOnce(t *testing.T) {
	top := gitRepo(t, map[string]string{"a/package.json": "{}", "b/package.json": "{}", "package-lock.json": "{}"}, "package-lock.json")
	checkListing(t, toolsReplyOf(t, top), "package-lock.json", nil, false)
}

func TestToolsNamesEveryProjectThatFails(t *testing.T) {
	top := gitRepo(t, map[string]string{
		"a/package.json": "{}", "a/package-lock.json": "{}", "a/yarn.lock": "", "b/package.json": "{}", "b/package-lock.json": "{}", "b/.pnp.cjs": "",
	})
	resp := toolsResponseOf(t, top)
	if resp.Environment == nil || len(resp.Tools) != 0 {
		t.Fatalf("got %+v; one unusable project fails the listing, or its tools would be missing without a word", resp)
	}
	mustMention(t, resp.Environment.Message, top, "a holds more than one lockfile", "b/.pnp.cjs")
}
