# manifest-discovery Specification

## Purpose

How assure finds the manifest that governs a working directory, either in the repo's work tree or
in the user's config directory, and where each kind of manifest keeps its waivers, coverage
resolutions, and run state.

## Requirements

### Requirement: In-repo manifest discovery

assure SHALL look for `assurance.yaml` in the working directory and each parent directory, nearest
first. The first one found is the in-repo manifest, and the directory holding it is the root that
assure tests and diffs.

#### Scenario: Manifest in a parent directory
- **WHEN** assure runs in `<repo>/internal/core` and the only manifest is `<repo>/assurance.yaml`
- **THEN** assure uses `<repo>/assurance.yaml` and treats `<repo>` as the root

#### Scenario: Manifest in a subdirectory of the git repo
- **WHEN** assure runs in `<repo>/svc/api` and the only manifest is `<repo>/svc/assurance.yaml`
- **THEN** assure uses `<repo>/svc/assurance.yaml` and treats `<repo>/svc` as the root, as before this change

### Requirement: User-level manifest discovery

When no in-repo manifest is found, assure SHALL look for a user-level manifest at
`$HOME/.config/assure/repos/<origin>/assurance.yaml`, where `<origin>` is the normalized URL of the
`origin` remote of the git repository containing the working directory. The repository's top-level
directory is then the root that assure tests and diffs.

#### Scenario: User-level manifest for the current origin
- **WHEN** assure runs anywhere inside a clone whose `origin` is `git@github.com:org/repo.git`, the work tree has no `assurance.yaml`, and `$HOME/.config/assure/repos/github.com/org/repo/assurance.yaml` exists
- **THEN** assure uses that file and treats the clone's top-level directory as the root

#### Scenario: Linked worktree
- **WHEN** assure runs in a linked worktree of that clone
- **THEN** assure uses the same user-level manifest and treats the worktree's top-level directory as the root

#### Scenario: No origin remote
- **WHEN** the working directory is in a git repository with no `origin` remote and no in-repo manifest exists
- **THEN** assure finds no manifest

#### Scenario: Not a git repository
- **WHEN** the working directory is not inside a git repository and no in-repo manifest exists
- **THEN** assure finds no manifest

### Requirement: Origin URL normalization

assure SHALL normalize a remote URL to `host/path` by removing the scheme, any user and password,
any port, a trailing `.git`, and a trailing `/`, and by lowercasing the host. scp-style
`user@host:path` and URL-style `scheme://host/path` forms of one repository SHALL normalize to the
same string.

#### Scenario: SSH and HTTPS forms agree
- **WHEN** the remote is any of `git@github.com:org/repo.git`, `ssh://git@github.com/org/repo.git`, `https://github.com/org/repo`, `https://user@GitHub.com/org/repo.git/`
- **THEN** each normalizes to `github.com/org/repo`

#### Scenario: Nested group path
- **WHEN** the remote is `https://gitlab.com/group/sub/repo.git`
- **THEN** it normalizes to `gitlab.com/group/sub/repo`

#### Scenario: Remote that is a local path
- **WHEN** the remote is a filesystem path or a `file://` URL
- **THEN** assure finds no user-level manifest for it

### Requirement: Alternate remotes through match

A user-level manifest MAY list remote URLs under a top-level `match:` key. assure SHALL normalize
each and use that manifest for any repository whose normalized `origin` equals one of them, when no
manifest exists at the repository's own `<origin>` path. Two or more manifests matching one origin
through `match:` SHALL be an error naming every matching file.

#### Scenario: Fork matched through match
- **WHEN** the clone's `origin` is `git@github.com:me/repo.git`, no manifest exists under `repos/github.com/me/repo/`, and `repos/github.com/org/repo/assurance.yaml` lists `https://github.com/me/repo` under `match:`
- **THEN** assure uses `repos/github.com/org/repo/assurance.yaml`

#### Scenario: Own path beats match
- **WHEN** a manifest exists at the origin's own path and another manifest lists the same origin under `match:`
- **THEN** assure uses the manifest at the origin's own path

#### Scenario: Ambiguous match
- **WHEN** two user-level manifests both list the clone's origin under `match:` and neither sits at the origin's own path
- **THEN** assure exits non-zero with an error naming both files

### Requirement: In-repo manifest takes precedence

When both an in-repo manifest and a user-level manifest apply, assure SHALL use the in-repo
manifest alone and warn, naming the ignored user-level file. The two manifests SHALL never be
merged.

#### Scenario: Both present
- **WHEN** the work tree has `assurance.yaml` and a user-level manifest exists for its origin
- **THEN** assure uses only the in-repo manifest and its output includes a warning naming the user-level file

### Requirement: Location of waivers and coverage resolutions

assure SHALL read `waivers.yaml` and `coverage-resolutions.yaml` from `.assure/` under the root for
an in-repo manifest, and from the directory holding the manifest for a user-level manifest.

#### Scenario: User-level waivers
- **WHEN** a user-level manifest at `repos/github.com/org/repo/assurance.yaml` is in use and `repos/github.com/org/repo/waivers.yaml` waives an objective
- **THEN** the waiver applies

#### Scenario: In-repo waivers ignored under a user-level manifest
- **WHEN** a user-level manifest is in use and the work tree also contains `.assure/waivers.yaml`
- **THEN** assure does not read the work tree's waivers

### Requirement: Location of run state

assure SHALL write run state (evidence, audit findings, the report, stop state, and the adapter
cache) to `.assure/state/` under the root for an in-repo manifest, and to `assure/state/` under the
current worktree's git directory for a user-level manifest. A run with a user-level manifest SHALL
create no file in the work tree.

#### Scenario: Separate state per worktree
- **WHEN** a user-level manifest is in use in two worktrees of one clone
- **THEN** each worktree's run state is under its own git directory, and neither sees the other's evidence

#### Scenario: Clean work tree after a run
- **WHEN** `assure check` runs to completion under a user-level manifest in a clean clone
- **THEN** `git status --porcelain --ignored` prints nothing new

### Requirement: Hooks fire for either kind of manifest

The plugin's hook shim SHALL exit 0 without output only when neither an in-repo nor a user-level
manifest applies to the working directory. Otherwise it SHALL run the hook as it does today.

#### Scenario: User-level manifest only
- **WHEN** a session starts in a clone that has a user-level manifest and no in-repo manifest
- **THEN** the SessionStart hook injects the level map

#### Scenario: No manifest at all
- **WHEN** a session starts in a repository with neither kind of manifest
- **THEN** the hook exits 0 with no output, and the `assure` binary is not invoked

### Requirement: Writing a user-level manifest template

`assure init --user` SHALL write the manifest template to the user-level path for the current
repository's origin, creating parent directories. It SHALL refuse, exiting non-zero without
writing, when that file already exists or the repository has no `origin` remote. `assure init`
without `--user` SHALL behave as before.

#### Scenario: First user-level init
- **WHEN** `assure init --user` runs in a clone of `github.com/org/repo` and no user-level manifest exists for it
- **THEN** `$HOME/.config/assure/repos/github.com/org/repo/assurance.yaml` contains the template and the command prints its path

#### Scenario: Existing file
- **WHEN** `assure init --user` runs and the user-level file already exists
- **THEN** the command exits non-zero, names the file, and leaves it unchanged

#### Scenario: No origin
- **WHEN** `assure init --user` runs in a repository without an `origin` remote
- **THEN** the command exits non-zero and writes nothing
