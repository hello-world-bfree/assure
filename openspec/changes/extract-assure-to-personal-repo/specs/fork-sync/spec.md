# Spec Delta

## Purpose

One-way synchronisation of this repo into the `plugins/hallow-assurance/` copy inside
`hallow-inc/claude-plugins`, so both copies stay identical apart from the names each side owns.

## ADDED Requirements

### Requirement: Sync direction is one-way
The sync SHALL copy from this repo to the Hallow copy only. It SHALL NOT write to this repo.

#### Scenario: Source unchanged after sync
- **WHEN** the sync runs to completion
- **THEN** `git status --porcelain` in this repo prints the same output as before the run

### Requirement: Destination is validated before any write
The sync SHALL refuse to run, writing nothing, unless the destination is a subdirectory of a git working tree other than this repo, and the destination's `go.mod` declares module `github.com/hallow-inc/claude-plugins/plugins/hallow-assurance`.

#### Scenario: Destination is not inside a git repo
- **WHEN** the destination path is not inside a git working tree
- **THEN** the sync exits non-zero and the destination is unchanged

#### Scenario: Destination names the wrong module
- **WHEN** the destination's `go.mod` declares any other module path, or is missing
- **THEN** the sync exits non-zero, names the module it found, and the destination is unchanged

#### Scenario: Destination resolves to this repo
- **WHEN** the destination's git top-level directory is this repo's top-level directory
- **THEN** the sync exits non-zero and nothing is written

### Requirement: Drift guard refuses a dirty destination
The sync SHALL refuse to run when the destination path has uncommitted changes, tracked or untracked, in the enclosing repo.

#### Scenario: Uncommitted edit in destination
- **WHEN** a file under `plugins/hallow-assurance/` is modified and not committed
- **THEN** the sync exits non-zero, lists the dirty paths, and changes no file

#### Scenario: Untracked file in destination
- **WHEN** an untracked file exists under `plugins/hallow-assurance/`
- **THEN** the sync exits non-zero and the untracked file still exists

### Requirement: Shared files mirror the source
For every path not in the fork-owned set, the sync SHALL make the destination match the source: new files are added, changed files overwritten, and files absent from the source deleted.

#### Scenario: File deleted in source
- **WHEN** a shared file exists in the destination but not in the source
- **THEN** after the sync the file no longer exists in the destination

#### Scenario: Shared file identical apart from rewrites
- **WHEN** the sync completes
- **THEN** each shared file in the destination equals its source file with only the name rewrites applied

### Requirement: Fork-owned files are never synced
The sync SHALL NOT create, modify, or delete these destination paths: `layout_test.go`, `plugin/.claude-plugin/plugin.json` (except its `version` field), `plugin/INSTALL.md`, `assurance.yaml`, `.assure/`, `CLAUDE.md`, `go.mod`, `go.sum`, `LICENSE`, `.claude-plugin`, `.git`, `.claude`, `.github`, `docs`, `scripts`, `openspec`, `__docs`, `__to_delete`.

#### Scenario: Source layout file differs
- **WHEN** this repo's `layout_test.go` names marketplace path `.claude-plugin/marketplace.json` and the destination's names `../../.claude-plugin/marketplace.json`
- **THEN** after the sync the destination's `layout_test.go` is byte-identical to before

#### Scenario: Fork-owned file absent from source
- **WHEN** the destination has `CLAUDE.md` and this repo does not
- **THEN** the destination's `CLAUDE.md` still exists after the sync

### Requirement: Version number crosses into the destination manifest
The sync SHALL set the `version` field of the destination's `plugin/.claude-plugin/plugin.json` to the source's value, leaving every other field of that file unchanged.

#### Scenario: Version bumped in source
- **WHEN** the source `plugin.json` has `"version": "0.4.0"` and the destination has `"version": "0.3.0"`, `"name": "hallow-assurance"`, `"license": "LicenseRef-Hallow-Internal"`
- **THEN** the destination has `"version": "0.4.0"`, `"name": "hallow-assurance"`, `"license": "LicenseRef-Hallow-Internal"`

### Requirement: Module path is rewritten
The sync SHALL replace `github.com/hello-world-bfree/assure` with `github.com/hallow-inc/claude-plugins/plugins/hallow-assurance` in every non-binary shared file in the destination, whatever the file's extension. The module rewrite SHALL complete before any plugin-name rewrite.

#### Scenario: File without an extension
- **WHEN** `plugin/bin/assure-hook` contains `go install github.com/hello-world-bfree/assure/cmd/assure-hook@v0.4.0`
- **THEN** the destination copy contains `go install github.com/hallow-inc/claude-plugins/plugins/hallow-assurance/cmd/assure-hook@v0.4.0`

#### Scenario: Binary file untouched
- **WHEN** a shared binary file contains the byte sequence of the source module path
- **THEN** the destination copy is byte-identical to the source copy

### Requirement: Plugin name is rewritten only where it is an identifier
The sync SHALL rewrite `assure:<name>` to `hallow-assurance:<name>` for each `<name>` in this run's `plugin/skills/*` directories and `plugin/agents/*.md` basenames, `.claude/assure.local.md` to `.claude/hallow-assurance.local.md`, `.config/assure/` to `.config/hallow-assurance/`, and `package assureplugin_test` to `package hallowassurance_test`. No other occurrence of `assure` SHALL change.

#### Scenario: Skill namespace in prose
- **WHEN** `ci/fuzz-nightly.sh` contains `/assure:bugfix` and `plugin/skills/bugfix/` exists
- **THEN** the destination copy contains `/hallow-assurance:bugfix`

#### Scenario: Newly added skill
- **WHEN** a new directory `plugin/skills/triage/` exists in the source and a file contains `assure:triage`
- **THEN** the destination copy contains `hallow-assurance:triage` with no change to the sync script

#### Scenario: CLI uses of assure preserved
- **WHEN** a shared file contains `assure: %v`, `assure-adapter-go`, `.assure/`, `assurance.yaml`, or the Lean package name `assure`
- **THEN** each of those strings is unchanged in the destination copy

#### Scenario: Name that is not a skill or agent
- **WHEN** a file contains `assure:config` and no skill or agent named `config` exists
- **THEN** `assure:config` is unchanged in the destination copy

### Requirement: Post-sync check fails loud
After rewriting, the sync SHALL exit non-zero if any `assure:<skill-or-agent>` token remains in the destination, or if `go mod tidy`, `go vet ./...`, or `go test ./...` fails in the destination. The destination is left as written so the failure can be inspected.

#### Scenario: Missed rewrite
- **WHEN** a shared file still contains `assure:verifier` after the rewrite step
- **THEN** the sync exits non-zero and prints the file and line

#### Scenario: Tests fail in destination
- **WHEN** `go test ./...` fails in the destination
- **THEN** the sync exits non-zero and prints the failing output

### Requirement: Sync is idempotent
A second run with an unchanged source, after the first run's output is committed, SHALL leave the destination unchanged.

#### Scenario: Second run
- **WHEN** the sync runs, its output is committed in the destination repo, and the sync runs again
- **THEN** `git status --porcelain -- plugins/hallow-assurance` in the destination repo prints nothing

### Requirement: Round-trip on first run
At cutover, a sync of this repo's import commit SHALL produce no diff in the destination, which proves the name rewrites invert the import's renames exactly.

#### Scenario: First sync after import
- **WHEN** this repo holds the import of `plugins/hallow-assurance/` at release `vX.Y.Z` with names converted to the `assure` forms, and the destination is at the same release
- **THEN** after the sync, `git diff -- plugins/hallow-assurance` in the destination repo is empty

### Requirement: Sync stops at a modified working tree
The sync SHALL NOT commit, push, open pull requests, or create tags. On success it SHALL print the tag command `git tag plugins/hallow-assurance/v<version>` for the version it synced.

#### Scenario: Successful sync
- **WHEN** the sync completes successfully at version `0.4.0`
- **THEN** the destination repo has no new commits or tags, and the output includes `git tag plugins/hallow-assurance/v0.4.0`
