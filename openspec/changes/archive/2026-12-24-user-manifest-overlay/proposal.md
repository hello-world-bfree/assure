# Proposal

## Why

assure is a personal tool now, and most code it should check lives in repositories that will never
adopt it. Today a repo only counts as adopted when an `assurance.yaml` sits in its work tree. So
using assure on someone else's repo means writing a manifest into every clone and worktree, hiding
it and `.assure/` with `.git/info/exclude`, and remembering to do it again on each new clone.
Keeping manifests outside the repo, under the user's config directory, removes that setup and
leaves nothing in the repo that could be committed.

## What Changes

- A manifest can live in either of two places. Discovery checks them in order:
  1. `assurance.yaml` in the work tree, found by walking up from the current directory, as today.
     The repo's own manifest is committed and CI can run it.
  2. A **user-level manifest** at `~/.config/assure/repos/<origin>/assurance.yaml`. `<origin>` is
     the repo's `origin` remote URL, normalized to `host/owner/repo`: no scheme, no user, no
     `.git` suffix. `git@github.com:org/repo.git` and `https://github.com/org/repo` both map to
     `github.com/org/repo`.
  3. If neither exists, the repo is not adopted. The CLI reports no manifest and the hooks exit 0.
- If a repo has both, the in-repo manifest wins and assure warns that the user-level one is being
  ignored. The two are never merged.
- A user-level manifest may list other remote URLs under `match:`. It then also applies to
  checkouts whose `origin` is one of those, such as a fork or a renamed remote.
- `waivers.yaml` and `coverage-resolutions.yaml` sit in the same directory as whichever manifest
  was found: under `.assure/` for an in-repo manifest, or next to `assurance.yaml` in the
  user-level directory.
- Run state for a repo using a user-level manifest (evidence, audit findings, the report, stop
  state, the adapter cache) goes under `$(git rev-parse --git-dir)/assure/state`. Each worktree
  gets its own state, and git never lists or commits it. In-repo manifests keep
  `.assure/state/`.
- Internally, the single root `Manifest.Root` splits into three:
  - **RepoRoot**: the git top level; what gets tested and diffed.
  - **ConfigDir**: the manifest's directory; holds waivers and resolutions.
  - **StateDir**: where run state goes.
  Every path now relative to `Root` resolves against one of the three instead.
- `plugin/bin/assure-hook` checks for a user-level manifest before exiting early, so the hooks
  fire in repos with only a user-level manifest.
- `assure init --user` prints the template to the user-level path for the current repo's origin.
  It refuses if that file already exists or the repo has no `origin` remote. Plain `assure init`
  is unchanged.
- The plugin README's "Solo, local-only" section and the audit skill's `.git/info/exclude`
  instructions are replaced by the user-level manifest.

## Capabilities

### New Capabilities
- `manifest-discovery`: how assure finds the manifest for a working directory, where waivers,
  coverage resolutions, and run state live for each kind of manifest, how the origin URL is
  normalized, and what the hook shim does when it finds no manifest.

### Modified Capabilities
None. The project has no specs yet.

## Impact

- **Code:**
  - `internal/core/manifest.go`: discovery and the root split.
  - Path constants in `internal/core/{stopstate,waivers,resolutions}.go`,
    `internal/app/{check,audit,evaluate}.go`, and `internal/adapterproto/cache.go`.
  - The `git status` exclusion in `internal/app/audit.go:103`.
  - `cmd/assure/init.go`.
  - `plugin/bin/assure-hook`.
- **Hook latency:** unchanged for users with no user-level manifests. Once
  `$HOME/.config/assure/repos/` exists, the shim starts the binary in unadopted repos so it can
  run discovery (design Decision 4).
- **Docs:** `plugin/README.md`, `plugin/skills/audit/SKILL.md` (step 2 exit-2 advice), and the
  user-level config notes in `plugin/skills/audit/destinations.md`, which already uses
  `~/.config/assure/`. Every doc that hardcodes a `.assure/` path also changes: the audit skill's
  findings path, the resolutions and waivers paths in `plugin/skills/assure-testing/SKILL.md` and
  the TypeScript adapter's `reference.md`, and the "leave `.assure/` alone" line in the three
  agents.
- **Compatibility:** repos with an in-repo manifest behave as before.
- **Hook protocol:** unchanged, but the shim's discovery changes, so shim and binary must be
  upgraded together. The next release bumps the minor version.
