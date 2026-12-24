# Design

## Context

See proposal.md § Why. The requirements are in `specs/manifest-discovery/spec.md`.

Today `core.FindManifest` walks up from the working directory for `assurance.yaml`, and
`LoadManifest` sets `Manifest.Root` to that file's directory. 45 non-test sites use `Root`. Every
path assure writes or reads besides the manifest is a constant relative to `Root`:
`.assure/waivers.yaml`, `.assure/coverage-resolutions.yaml`, `.assure/state` and four paths under
it (`EvidenceDir`, `AuditDir`, `ReportFile`, `CacheFile`). `plugin/bin/assure-hook` repeats the
walk in `sh` and exits 0 when it finds nothing, so that unadopted repos never start the binary.

`schemas/manifest.schema.json` sets `additionalProperties: false`, so a `match:` key is rejected
today. The user config directory is `$HOME/.config/assure/`, already used by
`plugin/skills/audit/destinations.md` for `audit.yaml`; it doesn't read `XDG_CONFIG_HOME`.

## Goals / Non-Goals

**Goals**
- A repo with an in-repo manifest resolves every path exactly as before, subdirectory manifests
  included.
- An unadopted repo pays no more hook latency than today unless the user has created at least one
  user-level manifest.

**Non-Goals**
- Merging or layering the two manifests. The spec rules it out.
- Honoring `XDG_CONFIG_HOME`. The existing `audit.yaml` path doesn't, and two rules for one
  directory would be worse than either.
- Migrating an in-repo manifest to the user level. Moving the file and its `.assure/` YAML by hand
  is enough.

## Decisions

### 1. Three roots on `Manifest`, set by the discovery result

`Manifest.Root` is replaced by `RepoRoot`, `ConfigDir`, and `StateDir`, all absolute:

| Kind | RepoRoot | ConfigDir | StateDir |
|---|---|---|---|
| in-repo | the manifest's directory | `RepoRoot/.assure` | `RepoRoot/.assure/state` |
| user-level | `git rev-parse --show-toplevel` | the manifest's directory | `git rev-parse --absolute-git-dir` + `/assure/state` |

The path constants lose their `.assure/` and `.assure/state/` prefixes (`WaiversFile =
"waivers.yaml"`, `EvidenceDir = "evidence"`, ...) and join onto `ConfigDir` or `StateDir`.

In-repo `RepoRoot` stays the manifest's directory rather than the git top level, because a
manifest in a subdirectory scopes tests and diffs to it today.

*Alternative rejected:* keep `Root` and add a single `StateDir`. Waivers and resolutions would
still resolve under `Root`, so a user-level manifest would read them from the work tree, which
the spec forbids.

*Alternative rejected:* `Root` as a method returning `RepoRoot`. It hides which of the three a
caller meant, and the compiler finding all 45 sites is the point of the rename.

### 2. Discovery returns a location, not a path

`FindManifest(dir)` returns `Location{File, Kind, RepoRoot, ConfigDir, StateDir}`, and
`LoadManifest(Location)` copies the roots onto the `Manifest`. Order follows the spec:

1. Walk up for `assurance.yaml`. If found, the kind is in-repo. If a user-level manifest also
   applies (steps 2–3), add a warning to `Manifest.Warnings`. Today only `assure context` prints
   those (`cmd/assure/context.go:56`), so `check`, `evaluate`, and the SessionStart hook's
   context text gain the same printing; for the hook, the warning goes in the injected text,
   since its stderr isn't shown.
2. Otherwise run `git -C dir rev-parse --show-toplevel --absolute-git-dir` and
   `git -C dir remote get-url origin`. Any failure means no manifest.
3. Normalize the origin (Decision 3) and look for `repos/<origin>/assurance.yaml`. If missing,
   scan `repos/**/assurance.yaml`, decode only each file's `match:` list, and collect the files
   listing the origin. One match is used; more than one is an error naming all of them.

The `match:` scan parses each manifest's YAML once per discovery. A user with tens of manifests
costs milliseconds, and it runs only when the origin's own path has none.

### 3. Origin normalization is a pure function with a fuzz target

`NormalizeRemote(string) (string, bool)` lives in `internal/decode`, beside the other
input-handling code, so its fuzz target counts toward `VER-ROBUST-FUZZ` for that component.
It returns false for local paths and `file://` URLs.

The fuzz target checks two properties: the result never contains a scheme, a `user@`, a port, or
a trailing `.git` or `/`, or a path segment that is empty, `.` or `..`; and normalizing `https://` plus a result returns it unchanged. A bare `host/path` is read as a local path, as git reads it, so the fixed point is checked through the URL form. A table test covers
the spec's scenarios.

*Alternative rejected:* `net/url` alone. It doesn't parse scp-style `git@host:path`, which is the
most common origin form.

### 4. The hook shim defers to the binary only when user-level manifests exist

When the walk finds no `assurance.yaml`, the shim checks whether `$HOME/.config/assure/repos` is
a directory. If not, it exits 0 as today. If so, it runs `assure hook <event>`, and the binary
exits 0 with no output when its own discovery finds nothing.

This replaces the proposal's plan of a `git remote get-url origin` call in the shim. The shim
would have needed normalization and `match:` scanning in `sh`, a second implementation of
Decision 3 to keep in step. With this design, users without user-level manifests pay nothing, and
users with them pay one binary start in unadopted repos.

### 5. `match:` is a manifest schema key, warned on in-repo

`match` is added to `manifest.schema.json` as an array of strings. In an in-repo manifest it has
no meaning, so `parseManifest` adds a warning instead of failing; a committed manifest shouldn't
break when someone copies a user-level one into a repo.

### 6. `assure init --user` reuses the template

`--user` resolves the path with Decisions 2–3, refuses if the file exists or there's no origin,
creates parent directories, and writes the same template plain `init` writes. It doesn't create
`waivers.yaml` or `coverage-resolutions.yaml`; both are optional today.

### 7. `audit`'s clean-tree check keeps its exclusion only when state is in the tree

`audit.go:103` runs `git status --porcelain -- . :(exclude).assure/state`. With a user-level
manifest, state is in the git directory, which `git status` never lists, so the exclusion is
dropped for that kind.

## Risks / Trade-offs

- [Two clones with different origins share nothing] → `match:` covers forks; for a remote rename,
  move the directory.
- [A user-level manifest silently stops applying when `origin` changes] → `assure check` already
  reports "no manifest" in that case, and the SessionStart hook injects nothing, which is visible.
- [State under `.git/` is lost on `git worktree remove`] → it's run state, rebuilt by the next
  run. Waivers and resolutions live in `ConfigDir`, so nothing durable is lost.
- [A stale binary with a new shim] → the shim now runs `assure hook` in unadopted repos when
  user-level manifests exist. An old binary there prints "no assurance.yaml found". The protocol
  version bump (Migration) makes the shim refuse the old binary first.

## Migration Plan

1. Bump the hook protocol from 3 to 4 in the shim and the binary, so a mismatched pair reports
   the mismatch instead of misbehaving.
2. Release as the next minor version. In-repo users need no action.
3. Rollback: reinstall the previous binary and plugin together. User-level manifests are ignored
   by the old pair; nothing in any repo needs undoing.
