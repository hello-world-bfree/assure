# Tasks

## 1. Origin normalization

- [x] 1.1 Add `NormalizeRemote(string) (string, bool)` to `internal/decode` (design Decision 3); verify a table test covers every remote in the spec's "Origin URL normalization" scenarios, including the local-path and `file://` cases returning false
- [x] 1.2 Add a fuzz target for `NormalizeRemote` checking that a result holds no scheme, `user@`, port, trailing `.git` or trailing `/` and no empty, `.` or `..` segment, and that normalizing `https://` plus a result returns it unchanged; verify `go test -run '^Fuzz' ./internal/decode` passes and `go test -fuzz FuzzNormalizeRemote -fuzztime 60s ./internal/decode` finds nothing

## 2. Discovery

- [x] 2.1 Add `match` to `schemas/manifest.schema.json` as an array of strings; verify the schema tests pass and a manifest with `match:` loads
- [x] 2.2 Change `core.FindManifest` to return `Location{File, Kind, RepoRoot, ConfigDir, StateDir}` and `LoadManifest` to take it (Decisions 1–2): in-repo walk first, then `git rev-parse --show-toplevel --absolute-git-dir` and `git remote get-url origin`, then `$HOME/.config/assure/repos/<origin>/assurance.yaml`, then the `match:` scan; update `internal/app/workspace.go` and `internal/hookio/hookio.go:155`; verify tests with `HOME` set to a temp dir cover every scenario under "In-repo manifest discovery", "User-level manifest discovery" (linked worktree included) and "Alternate remotes through match"
- [x] 2.3 Add the warnings: a user-level manifest ignored because an in-repo one applies (naming the file), and `match:` in an in-repo manifest (Decision 5); verify the "Both present" scenario and an in-repo `match:` test both produce a warning in `Manifest.Warnings`

## 3. Root split

- [x] 3.1 Replace `Manifest.Root` with `RepoRoot`, `ConfigDir` and `StateDir`; drop the `.assure/` and `.assure/state/` prefixes from `WaiversFile`, `ResolutionsFile`, `StateDir`, `EvidenceDir`, `AuditDir`, `ReportFile` and `CacheFile` and join each onto its root; verify `go build ./...` passes, `grep -rn '"\.assure' --include='*.go' . | grep -v _test` finds only `core.InRepoLocation`, which defines the in-repo layout, and the existing test suite passes unchanged for in-repo manifests
- [x] 3.2 Keep `audit`'s `:(exclude).assure/state` pathspec only for an in-repo manifest (Decision 7); verify an audit under a user-level manifest in a clean clone does not report the tree as dirty
- [x] 3.3 Test the state and config locations under a user-level manifest; verify tests cover "User-level waivers", "In-repo waivers ignored under a user-level manifest", "Separate state per worktree" and "Clean work tree after a run" (`git status --porcelain --ignored` prints nothing new)
- [x] 3.4 Replace hardcoded `.assure/` paths in the plugin docs: the audit skill reads the findings file named by `assure audit`'s `audit: ... in <path>` line (`plugin/skills/audit/SKILL.md`, `destinations.md`, whose `file` destination moves beside that findings file), `coverage-resolutions.yaml` and `waivers.yaml` are named as living in the manifest's config directory (`plugin/skills/assure-testing/SKILL.md:90`, `adapters/typescript/assure-adapter-typescript/reference.md:147`), and the agents leave the user-level manifest directory alone as well as `.assure/` (`plugin/agents/{implementer,pruner,verifier}.md`); verify `grep -rn '\.assure/' plugin adapters --include='*.md'` lists only lines that also name the user-level case, apart from the `plugin/README.md` lines 6.2 replaces, and `go test -count=1 .` passes

## 4. Warning output

- [x] 4.1 Print `Manifest.Warnings` from `check` and `evaluate` (and `audit`) the way `cmd/assure/context.go:56` does, and put them in the SessionStart hook's injected text; verify a test per command shows the "Both present" warning, in the injected text for the hook

## 5. Hook shim

- [x] 5.1 In `plugin/bin/assure-hook`, when the walk finds no `assurance.yaml`, exit 0 only if `$HOME/.config/assure/repos` is not a directory, and otherwise run `assure hook <event>` (Decision 4); verify tests for "User-level manifest only" (SessionStart injects the level map) and "No manifest at all" (exit 0, no output, binary not invoked, checked with a stub `assure` on `PATH` that records calls)
- [x] 5.2 Bump the hook protocol from 3 to 4 in the shim (`expected=`) and in `assure hook protocol`; verify the shim reports a protocol mismatch against a stub binary printing 3

## 6. `assure init --user`

- [x] 6.1 Add `--user` to `cmd/assure/init.go` (Decision 6): resolve the path from the origin, refuse when the file exists or there is no origin, create parent directories, write the template, print the path; verify tests for "First user-level init", "Existing file" (file unchanged) and "No origin" (nothing written), and that plain `assure init` output is unchanged
- [x] 6.2 Replace the "Solo, local-only" section of `plugin/README.md` and the `.git/info/exclude` advice in `plugin/skills/audit/SKILL.md` step 2 with the user-level manifest and `assure init --user`; verify `grep -rn 'info/exclude' plugin` finds nothing and the README's commands run as written in a scratch clone

## 7. Integration

- [x] 7.1 In a scratch clone of a repo with no `assurance.yaml` and `HOME` pointed at a temp dir, run `assure init --user`, then the SessionStart hook through the shim, `assure check`, `assure audit .` and the Stop hook; verify each finds the user-level manifest, the work tree is unchanged (`git status --porcelain --ignored` empty), and state is under `$(git rev-parse --absolute-git-dir)/assure/state`
- [x] 7.2 Run the full suite; verify `go vet ./...` and `go test -count=1 ./...` pass

## Workflow follow-up

- Release as the next minor version with the shim and binary together (design Migration Plan).
- Archive the change.
