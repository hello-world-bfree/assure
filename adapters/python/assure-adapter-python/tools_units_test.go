package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestToolsListsEveryProjectBelowTheRoot(t *testing.T) {
	withPath(t, true)
	top := gitRepo(t, map[string]string{
		"go.mod": "", "agent/pyproject.toml": "", "agent/uv.lock": "", "parser/pyproject.toml": "", "parser/uv.lock": "",
		"evals/task/pyproject.toml": "",
	}, "agent/uv.lock")
	installAllTools(t, filepath.Join(top, "agent/.venv"), nil)
	r := toolsReplyOf(t, top)
	var want []toolEntry
	for _, n := range specToolNames {
		want = append(want,
			toolEntry{Name: n, Version: specRanges[n][0], PinnedBy: "agent/uv.lock", Install: "(cd ./agent && uv sync --locked)"},
			toolEntry{Name: n, PinnedBy: "parser/uv.lock", Install: "(cd ./parser && uv sync --locked)"})
	}
	got := slices.Clone(r.resp.Tools)
	for i := range got {
		got[i].untracked = false
	}
	if r.resp.Environment != nil || !slices.Equal(got, want) {
		t.Fatalf("got %+v\nwant %+v\neach project's tools, installed in its own directory", r.resp, want)
	}
	for i, e := range r.entries {
		if _, untracked := e["untracked"]; untracked != (r.resp.Tools[i].PinnedBy == "parser/uv.lock") {
			t.Fatalf("entry %d %s: untracked = %v; only parser/uv.lock is untracked", i, r.resp.Tools[i].PinnedBy, untracked)
		}
	}
}

func TestToolsProjectsSharingALockfileAreListedOnce(t *testing.T) {
	withPath(t, true)
	for lock, install := range map[string]string{"uv.lock": specInstall, "py/uv.lock": "(cd ./py && " + specInstall + ")"} {
		top := gitRepo(t, map[string]string{"py/a/pyproject.toml": "", "py/b/pyproject.toml": "", lock: ""}, lock)
		r := toolsReplyOf(t, top)
		if r.resp.Environment != nil || len(r.resp.Tools) != len(specToolNames) {
			t.Fatalf("%s: got %+v; assure rejects a tool listed twice for one pin", lock, r.resp)
		}
		for i, e := range r.resp.Tools {
			if e.Name != specToolNames[i] || e.PinnedBy != lock || e.Install != install {
				t.Fatalf("%s: entry %+v, want %s installed by %q", lock, e, specToolNames[i], install)
			}
		}
	}
}

func TestToolsNamesEveryProjectThatFails(t *testing.T) {
	withPath(t, true)
	top := gitRepo(t, map[string]string{
		"a/pyproject.toml": "", "a/uv.lock": "", "a/poetry.lock": "", "b/pyproject.toml": "", "b/uv.lock": "", "b/pdm.lock": "",
		"c/pyproject.toml": "", "c/uv.lock": "",
	})
	r := toolsReplyOf(t, top)
	if r.resp.Environment == nil || len(r.resp.Tools) != 0 {
		t.Fatalf("got %+v; one unusable project fails the listing, or its tools would be missing without a word", r.resp)
	}
	mustMention(t, r.resp.Environment.Message, "a/poetry.lock", "b/pdm.lock")
	if strings.Contains(r.resp.Environment.Message, "c/") {
		t.Fatalf("message %q names the project that is fine", r.resp.Environment.Message)
	}
}

func TestToolsProjectAtTheRootHidesThoseBelow(t *testing.T) {
	withPath(t, true)
	top := gitRepo(t, map[string]string{"pyproject.toml": "", "uv.lock": "", "sub/pyproject.toml": "", "sub/uv.lock": ""}, "uv.lock")
	checkListing(t, toolsReplyOf(t, top), "uv.lock", nil, false)
}
