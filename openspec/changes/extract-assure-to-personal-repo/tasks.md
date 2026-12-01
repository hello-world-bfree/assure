# Tasks

## 1. Precondition

- [x] 1.1 Record Hallow's answer on keeping a synced personal copy of `LicenseRef-Hallow-Internal` code in proposal.md § Why; verify the answer is a yes before starting group 3
- [x] 1.2 Confirm module path `github.com/hello-world-bfree/assure` and test package `assureplugin_test`; verify design.md D2 and spec `fork-sync` name the confirmed values

## 2. Hallow refactor (in hallow-inc/claude-plugins)

- [x] 2.1 Add `plugins/hallow-assurance/layout_test.go` holding marketplace path, plugin source path, and plugin name; switch `plugin_test.go` and `agents_test.go` to read them; verify `grep -n 'marketplace.json\|plugins/hallow-assurance' plugin_test.go` finds no literal and the root package tests pass (`go test ./...` also has a failure in `cmd/assure` that master has too; see 2.0)
- [x] 2.1a Move install/CI/release sections of `plugin/README.md` into `plugin/INSTALL.md`, and remove Hallow branding from every non-fork-owned file (D11); verify `grep -rIi hallow` outside fork-owned files finds only `hallow-assurance:<skill-or-agent>`, `.local.md`, `.config/`, `hallowassurance_test`, and module-path occurrences
- [x] 2.0 Fix `cmd/assure` `TestEvaluateUnproducedObjectiveFailsWithoutWaiver` (fails on master: "exit 0, want 1: missing evidence must block") before the 2.2 release; verify `go test ./...` passes — fixed on branch `assure/fix-unproduced-objective` (worktree `../claude-plugins-fix`): `toolPath` leaked gremlins from mise's go bin dir; merged in #102
- [x] 2.2 Open the PR and release it as the next patch version; verify tag `plugins/hallow-assurance/vX.Y.Z` exists on the merge commit

## 3. Import into this repo

- [x] 3.1 Copy `plugins/hallow-assurance/` at the 2.2 tag into this repo, excluding the fork-owned set; verify `diff -r` against the tag's tree lists only fork-owned paths
- [x] 3.2 Write this repo's fork-owned files: `layout_test.go` (marketplace `.claude-plugin/marketplace.json`, source `./plugin`, name `assure`), `plugin/.claude-plugin/plugin.json` (name `assure`, same version), `.claude-plugin/marketplace.json`, `go.mod` (module `github.com/hello-world-bfree/assure`), `assurance.yaml`, `CLAUDE.md`; verify `go mod tidy` leaves `go.mod` unchanged
- [x] 3.3 Convert names to the `assure` forms of design.md D2 (module path, `hallow-assurance:<x>`, local settings path, config dir, test package); verify `grep -rI 'hallow' --exclude-dir=openspec --exclude-dir=.git .` finds nothing outside fork-owned files, and `go vet ./... && go test ./...` passes
- [ ] 3.4 Add CI in `.github/workflows/` running `go vet` and `go test` on push; verify the first run is green

## 4. Sync script

- [ ] 4.1 Write `scripts/sync-fork_test.sh`: builds a throwaway source and destination git repo per scenario in spec `fork-sync` and asserts the THEN clause; verify it runs and every scenario fails against an empty `scripts/sync-fork.sh`
- [ ] 4.2 Implement destination validation and drift guard (D7, D8); verify the validation and drift-guard scenarios in 4.1 pass
- [ ] 4.3 Implement rsync with `--delete` and the fork-owned exclude list, plus the `.version` copy with `jq` (D5, D6); verify the mirror, fork-owned, and version scenarios pass
- [ ] 4.4 Implement module-path then plugin-name rewrites over `grep -lI`-selected files, with the name set built from `plugin/skills/*` and `plugin/agents/*.md` (D2–D4); verify the rewrite scenarios pass, including the new-skill and `assure:config` cases
- [ ] 4.5 Implement post-sync leftover-token check, `go mod tidy`/`vet`/`test`, and the closing tag command (D9); verify the post-sync, idempotence, and stop-at-working-tree scenarios pass, and `shellcheck scripts/sync-fork.sh` is clean

## 5. Cutover

- [ ] 5.0 In claude-plugins, add `workflowsDir = "../../.github/workflows"` to `plugins/hallow-assurance/layout_test.go` (fork-owned, edited directly), on the branch the first sync runs on; verify `go vet ./...` passes there after the sync
- [ ] 5.1 Run `scripts/sync-fork.sh` against a clean claude-plugins checkout at the 2.2 tag plus 5.0; verify `git diff -- plugins/hallow-assurance` shows only `repo_test.go` reading `workflowsDir` (round-trip requirement; that one line was found during 3.3)
- [ ] 5.2 Add a line to claude-plugins `plugins/hallow-assurance/CLAUDE.md` (fork-owned, so edited directly) saying the directory is sync output and where the source lives; verify a following sync run leaves it unchanged

## Workflow follow-up

- Archive the change once group 5 is done.
- Store the cutover decision in memory-mcp as a one-line gist pointing at this change.
