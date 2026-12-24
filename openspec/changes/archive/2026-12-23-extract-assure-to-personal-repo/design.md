# Design

> **Superseded 2026-12-18:** the sync to `hallow-inc/claude-plugins` was dropped and the repo is personal-only (proposal.md § Why). The decisions below on sync, rewrites, the fork-owned file list, and cutover are kept as a record and are not built.

## Context

See proposal.md for motivation and scope.

The model is `g/scripts/sync-fork.sh`, which copies `g` into `go-utils`: it rsyncs every
top-level directory and root file except a never-sync list, uses `--delete` so shared paths
stay identical, refuses to delete untracked root files in the destination, and rewrites the
Go module path in text files. It handles one name and a repo-root-to-repo-root copy.

assure differs in three ways that shape this design:

1. **The destination is a subdirectory.** `plugins/hallow-assurance/` is its own Go module
   (`github.com/hallow-inc/claude-plugins/plugins/hallow-assurance`) inside a monorepo whose
   CI, reusable workflows, and marketplace manifest live at the monorepo root.
2. **Two names differ, not one.** The module path, and the plugin name (`assure` here,
   `hallow-assurance` there). The plugin name appears in skill and agent namespaces
   (`hallow-assurance:verifier`, `/hallow-assurance:bugfix`), `.claude/hallow-assurance.local.md`,
   `$HOME/.config/hallow-assurance/`, and the test package `hallowassurance_test`.
3. **`assure` already means other things.** It is the CLI error prefix (`assure: %v` in
   `cmd/assure/*.go`), the binary name in tests, the Lean package name
   (`formal/assure/lakefile.toml`), and a substring of `assure-adapter-*`, `.assure/`, and
   `assurance.yaml`.

`plugin_test.go` hard-codes the monorepo layout: it reads `../../.claude-plugin/marketplace.json`
and expects source `./plugins/hallow-assurance/plugin`.

## Goals / Non-Goals

**Goals:**
- A single command brings the Hallow copy up to date with this repo, and running it twice
  changes nothing the second time.
- A missed rewrite makes the sync fail; it never lands silently.
- Files both repos share are byte-identical after the sync, apart from the rewritten names.

**Non-Goals:**
- Syncing from Hallow back to this repo. Changes start here.
- Creating PRs or tags. The script stops at a modified working tree; the human commits, opens
  the PR, and tags after merge.
- Syncing CI. Each repo's workflows encode its own paths and tag scheme.
- Rewriting prose. "a repo governed by assure" reads correctly in both repos, because `assure`
  is the CLI's name.

## Decisions

**D1. Direction is one-way, this repo to Hallow.** Matches `g` to `go-utils`. All 99 commits
under `plugins/hallow-assurance/` so far are by the same author, so no other contributor's
work is at risk. *Alternative:* Hallow stays the source and this repo mirrors it — rejected,
because development moves here.

**D2. Plugin-name rewrite targets identifiers, built from the directory listing.** Each run
lists `plugin/skills/*` and `plugin/agents/*.md` and rewrites:

| This repo | Hallow copy |
|---|---|
| `assure:<skill-or-agent>` (also matches `/assure:<x>`) | `hallow-assurance:<skill-or-agent>` |
| `assure.local.md` (bare, or under `.claude/`) | `hallow-assurance.local.md` |
| `.config/assure/` | `.config/hallow-assurance/` |
| `package assureplugin_test` | `package hallowassurance_test` |

None of these patterns occurs in the current tree, so none can match the CLI prefix, binary
name, or Lean package. A new skill directory joins the rewrite set with no script change.
*Alternative:* blind `sed s/assure/hallow-assurance/` — rejected; it corrupts every
meaning listed in Context item 3. *Alternative:* a hand-kept pattern list — rejected; it
falls out of date when a skill is added, and the miss is silent.

`assureplugin_test` (confirmed 2026-11-30) is a token that occurs nowhere else, so the rewrite
cannot misfire. Renaming the package to a neutral name in both repos would also work, but it
adds a change to the Hallow refactor PR.

**D3. The module path is rewritten before the plugin name.** `hallow-assurance` is a
substring of the Hallow module path; this order keeps each rewrite from acting on the
other's output.

**D4. Files are chosen for rewriting by content, not extension.** `plugin/bin/assure-hook` has
no extension and contains the module path in its install advice; `ci/fuzz-nightly.sh` contains
`/hallow-assurance:bugfix`. The script rewrites every non-binary file under the destination
(`grep -lI`) that contains a source token, skipping `.git/`. *Alternative:* `g`'s extension
allowlist — rejected; it already misses `assure-hook`.

**D5. Each side keeps its own copy of the files that describe its layout.** Never synced:
`layout_test.go`, `plugin/.claude-plugin/plugin.json`, `plugin/INSTALL.md`, `assurance.yaml`,
`.assure/`, `CLAUDE.md`, `go.mod`, `go.sum`, `LICENSE`, `.claude-plugin/`, plus the plumbing directories `g` already excludes
(`.git .claude docs scripts __to_delete __docs openspec .github`). `layout_test.go` holds the
marketplace path, plugin source path, and plugin name that `plugin_test.go` and
`agents_test.go` check, and the shared-workflow dir that `repo_test.go` reads (Hallow `../../.github/workflows`, here `.github/workflows`, holding ported `assure-evaluate.yml` and `assure-audit.yml`). `plugin/INSTALL.md` holds the install, CI, and release instructions
(marketplace name, tag scheme, `uses:` lines); the shared `plugin/README.md` links to it.
*Alternative:* `sed` the two path literals in `plugin_test.go` — rejected; a third
layout-dependent test would need a third pattern, and nothing would notice the gap.

**D6. Version numbers are identical in both repos; only `.version` crosses into Hallow's
`plugin.json`.** The script sets the destination's `.version` from the source's with `jq`,
leaving the author, license, homepage, and name fields alone. A version number then means the
same code in both repos, and the install-advice check in `plugin_test.go` passes on both sides.
*Alternative:* independent numbering — simpler script, but mapping a Hallow version to a
commit here needs a lookup.

**D7. Drift guard: refuse to run when the destination path is not clean.** Because the
destination sits inside the monorepo, `git -C <monorepo> status --porcelain -- plugins/hallow-assurance`
is the whole check. Uncommitted edits there would be destroyed by `--delete`. This replaces
`g`'s untracked-root-file guard, which a clean-path check already covers.

**D8. The destination is validated as a subdirectory of a git repo.** `g` checks that the
destination is a repo; here the destination is a subdirectory, so the script checks
`git rev-parse --show-toplevel` from it resolves to a different, existing directory and that
`<dest>/go.mod` names the expected module.

**D9. Post-sync check.** After rewriting, the script searches the destination for any
`assure:<skill-or-agent>` token left over, then runs `go mod tidy`, `go vet ./...`, and
`go test ./...` in the destination. Any leftover token or failure exits non-zero.

**D10. Fresh start.** The first commit here is an import of `plugins/hallow-assurance/` at a
release tag, with no history or tags carried over. Commit messages in the Hallow repo remain
the record for decisions made before the move.

**D11. Shared files carry no Hallow branding.** Prose and program output say `assure`
("a repo governed by assure", "assure context", the `assurance.yaml` header), in both repos.
`CHARTER.md` stays shared with its Hallow and monorepo references removed; `assure init`
cites "Choosing a level in assure's CHARTER.md" instead of a hallow-inc URL. Done in the
Hallow refactor PR, so the first sync has nothing to change. Hallow mentions remain only in
fork-owned files. *Alternative:* rewrite prose during sync — rejected; the user judged
branding unimportant for an internal tool, and every prose pattern is one more rewrite that
can miss.

## Risks / Trade-offs

- [A Hallow colleague edits `plugins/hallow-assurance/` directly and merges it] → the next sync
  deletes the edit. The D7 guard only sees uncommitted work, not merged commits. Mitigation:
  before syncing, diff the destination against the previous sync's output (the commit of the
  last sync PR); a non-empty diff means port the change here first.
- [A new identifier form of the plugin name appears, e.g. a hook matcher `assure__check`] →
  D2 does not rewrite it and D9's check does not look for it. Mitigation: D9's `go test` run
  catches it if a test covers the name; add the form to D2 when found.
- [The source tree gains a file that names the Hallow module path or tag scheme directly] →
  it would be rewritten in reverse nowhere. Mitigation: those facts belong in `layout_test.go`
  or the fork-owned files; review any new mention of `hallow` in this repo.
- [Tags are cut by hand on the Hallow side] → a missed tag leaves `go install …@vX.Y.Z`
  failing there. Mitigation: the script's closing output prints the exact tag command.

## Migration Plan

1. Settle the license question (proposal.md, Why). Done 2026-11-30: permitted.
2. In `hallow-inc/claude-plugins`: PR adding `layout_test.go` and switching `plugin_test.go`
   to read from it. Release it as the next patch version.
3. Here: import `plugins/hallow-assurance/` at that release; add this repo's `layout_test.go`,
   `plugin.json` (name `assure`), marketplace manifest, `assurance.yaml`, CI; rename names to
   the `assure` forms in D2; confirm `go test ./...` passes.
4. Write `scripts/sync-fork.sh`. First run against claude-plugins must produce an empty
   `git diff` for `plugins/hallow-assurance/`; that proves the rewrites round-trip.
5. From then on, development happens here.

Rollback: before step 5, abandon this repo; the Hallow copy is unchanged except for the
`layout_test.go` refactor, which stands on its own.

## Open Questions

- Whether `.lean` files under `formal/` ever need a plugin-name rewrite. None contain one
  today; D4's content-based selection would cover them if one appears.
