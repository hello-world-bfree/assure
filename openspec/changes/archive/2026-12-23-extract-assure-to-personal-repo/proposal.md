# Proposal

## Why

assure (the `assure` CLI, its language adapters, and the Claude Code plugin) lives at
`plugins/hallow-assurance/` inside `hallow-inc/claude-plugins`, so it can only be developed and
released from that monorepo. Making this repo the source of truth lets assure be developed for
personal use, while a sync script keeps the Hallow copy identical apart from names — the same
arrangement `g` already has with `hallow-inc/go-utils` via `g/scripts/sync-fork.sh`.

**Precondition, met 2026-11-30:** the Hallow copy declares `"license": "LicenseRef-Hallow-Internal"`.
Hallow permits a personal copy that is kept in sync.

**Descoped 2026-12-18:** this repo is personal-only. The one-way sync to
`hallow-inc/claude-plugins` is dropped: no `scripts/sync-fork.sh`, no cutover, no `fork-sync`
capability. The Hallow copy stays frozen at the release imported in task 3.1. Hallow's permission
above was granted for a copy kept in sync; whether it still holds without the sync is open with
Hallow.

The rest of this proposal describes the original plan. Only the import (group 3) and CI (task 3.4)
ship.

## What Changes

- This repo (`github.com/hello-world-bfree/assure`, plugin name `assure`) holds the assure
  source tree, starting from a single import commit of `plugins/hallow-assurance/` at a chosen
  release. No git history or tags are carried over.
- New `scripts/sync-fork.sh` copies this repo into `claude-plugins/plugins/hallow-assurance/`
  in one direction only: personal to Hallow. It rewrites the Go module path, and rewrites the
  plugin name only where it is used as an identifier: skill and agent namespaces, the local
  settings file, the user config directory, and the test package name.
- Each side keeps its own copy of the files that describe its repo layout: `layout_test.go`,
  `plugin/.claude-plugin/plugin.json`, `plugin/INSTALL.md`, `assurance.yaml`, `.assure/`,
  `CLAUDE.md`, `go.mod`, `go.sum`, `LICENSE`, `.github/`, the marketplace manifest. The sync never copies these, except the
  `version` field of `plugin.json`, so both repos release under identical version numbers.
- Prerequisite in `hallow-inc/claude-plugins`: move the layout facts that `plugin_test.go`
  hard-codes (marketplace path, plugin source path, plugin name) into a new `layout_test.go`,
  so `plugin_test.go` itself is identical in both repos. The same PR moves install, CI, and
  release instructions into `plugin/INSTALL.md` and removes Hallow branding from every other
  file (design D11).
- This repo gets its own CI and its own marketplace manifest (`.claude-plugin/marketplace.json`
  pointing at `./plugin`).

## Capabilities

### New Capabilities
None. `fork-sync` was planned and dropped with the sync.

### Modified Capabilities
None. The repo has no existing specs.

## Impact

- **hallow-inc/claude-plugins**: one refactor PR (`layout_test.go`). After the cutover,
  every change to `plugins/hallow-assurance/` arrives as sync output; editing it directly is
  overwritten by the next sync, so the drift guard refuses to sync when the destination has
  uncommitted changes.
- **Consumers of the Hallow copy**: output and docs say `assure` where they said
  `hallow-assurance` (D11); nothing else changes. The plugin name stays
  `hallow-assurance`, the module path stays the same, tags stay
  `plugins/hallow-assurance/vX.Y.Z`, and the reusable workflows `assure-audit.yml` and
  `assure-evaluate.yml` stay in claude-plugins.
- **Release flow**: tag `vX.Y.Z` here, run the sync, merge the Hallow PR, then tag
  `plugins/hallow-assurance/vX.Y.Z` on that merge commit by hand.
- **Toolchain**: the sync needs `rsync`, `sed`, `jq`, `git`, and `go` on the machine that
  runs it.
