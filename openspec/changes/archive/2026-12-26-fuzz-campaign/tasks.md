# Tasks

## 1. Tool spikes

Each settles a claim design.md rests on that was read from source, not run. If one fails, update
design.md before starting the group that uses it.

- [x] 1.1 In a scratch uv project, register a Hypothesis profile (`deadline=None`, `max_examples=N`) from a plugin loaded with `-p`, select it with `--hypothesis-profile`, and verify N examples run, a property's own `@settings(max_examples=...)` wins, and `--hypothesis-show-statistics` prints the count (Decision 5)
- [x] 1.2 In the same project, make a property fail, kill pytest during shrinking, and verify that rerunning with only `HYPOTHESIS_STORAGE_DIRECTORY` set and the default profile fails on a saved example (Decision 6)
- [x] 1.3 In a scratch vitest project with the `ASSURE_SEED` setup file, verify a failing property's printed seed equals `ASSURE_SEED` and that the reproduce command fails on the same counterexample; verify the seeds differ without the setup file (Decision 6)
- [x] 1.4 In a scratch Go module, verify that `-rapid.failfile=<absolute path>` reproduces a failure from a fail file saved outside the package (Decision 6)

## 2. Protocol and schemas

- [x] 2.1 Add `schemas/adapter-campaign.schema.json` (Decision 2) and register it in `schemas/schemas.go`; verify with a valid fixture for each target status and an invalid fixture per constraint, as `TestEveryConstraintIsLoadBearing` requires
- [x] 2.2 Add the optional `campaign` field to `adapter-describe`, move `describe` to protocol 3 in the schema, `adapterproto`, and all three adapters; verify an adapter answering 2 gives the "same release" message and one without `campaign` still describes
- [x] 2.3 Extend `audit-findings` with the `crasher` kind, `target`, `reproduce`, `input_file`, and the `campaign` object (Decision 7); verify existing audit fixtures still validate and a `crasher` without `reproduce` does not
- [x] 2.4 Add `RunCampaign` to `internal/adapterproto`, starting the adapter in its own process group and signalling the group on timeout and cancellation (Decision 3); verify with a fake adapter whose grandchild outlives it that no process remains after either

## 3. Shared adapter code

- [x] 3.1 Move the Python adapter's `workTree` and `copyEntry` into `internal/adapterkit`; verify the Python adapter's tests pass unchanged and a new test covers an uncommitted edit, an ignored file, a deleted tracked file, and a symlink
- [x] 3.2 Add `ParseCampaign` for the subcommand's flags; verify each missing or malformed flag is rejected by name
- [x] 3.3 Add the share scheduler (Decision 5) with an injected clock; verify with a property test that shares never sum past the budget, an early finish is redistributed, and under 5 seconds each the kept subset depends on the seed
- [x] 3.4 Add run-seed derivation, crasher directory naming, and the coverage map's read and write; verify a corrupt or unreadable cache file is treated as absent

## 4. Go adapter

- [x] 4.1 List candidates and gather per-target coverage in a copy of the work tree (Decision 4); verify against a two-package module that a property in one package is selected for a line it runs in the other, an example-based test is not, and a target beside the scoped file that misses its lines is not
- [x] 4.2 Run native fuzz targets and parse `execs`; verify a target with a reachable crash yields a crasher holding the minimized corpus file and the module directory is unchanged
- [x] 4.3 Run rapid properties in growing rounds; verify a failing property's fail file is saved, its command fails when run, and a passing one reports runs and inputs
- [x] 4.4 Wire up `campaign`, replay, and `describe`, and document in `reference.md` how targets are found, including the rapid-helper limit; verify the response validates against the schema for passing, crashing, red, and not-run targets

## 5. Python adapter

- [x] 5.1 Gather per-property coverage with contexts, falling back to `fuzzFiles` when the coverage tools are missing; verify the spec scenarios "System-level property" and "Coverage tool missing"
- [x] 5.2 Add the Hypothesis plugin and rounds, with the example database in the adapter's temporary directory; verify that two rounds with one seed draw the same inputs for a function, a method, and a state machine, that a failure is saved to the database, that a property without the seed attribute fails the round, and that a passing property reports runs and inputs, and one slower than its share is `not-run`
- [x] 5.3 Save and replay the example database on failure, including after a kill during shrinking; verify the reproduce command fails on the reported example, and that a flaky property and one with `@settings(database=None)` each yield `reproduced: false`
- [x] 5.4 Wire up `campaign` and `describe` and update `reference.md`; verify the response validates for each target status and no `.hypothesis` directory appears in the work tree

## 6. TypeScript adapter

- [x] 6.1 Find test files importing fast-check and gather coverage per file in a copy with `node_modules` linked, falling back to `fuzzFiles`; verify a property file elsewhere in the unit is selected and an example-based test file is not
- [x] 6.2 Run rounds with a fresh 31-bit `ASSURE_SEED`, parse the failing test, seed, and counterexample; verify the command reproduces the failure, and that a unit without the setup file gets the explanation from Decision 6
- [x] 6.3 Wire up `campaign` and `describe` and update `reference.md`; verify the response validates for each target status and has no `inputs`

## 7. The `assure fuzz` command

- [x] 7.1 Resolve the changed-set scope from `AddedLines` (Decision 8); verify the scenarios under "Campaign scope"
- [x] 7.2 Add the orchestration in `internal/app` (Decision 3): budget per language, seed, coverage cache only on a clean tree, and `fuzz/findings.json`; verify with fake adapters the scenarios under "Budget split", "Coverage reuse", "Fresh inputs", "Saved crashers", and "Audit findings kept"
- [x] 7.3 Add `cmd/assure/fuzz.go` with flags, per-target lines, discovery time, saved-crasher count, the summary line, exit codes, and signal handling; verify the scenarios under "Exit status and summary" and "Time budget", and that SIGINT leaves no child process
- [x] 7.4 Verify "Evaluate after a crasher": the `assure evaluate` report is byte-identical before and after a campaign that found a crasher
- [x] 7.5 Add `fuzz` to the usage text, the command list and the Fuzz section in `CHARTER.md`, and a how-to in `plugin/README.md`; verify the README's commands run as written

## 8. Skills

- [x] 8.1 Teach `plugin/skills/audit/SKILL.md` the `crasher` kind: a crasher is a bug, so **act** hands it to `/assure:bugfix`, not the verifier; add it to `destinations.md`; verify `skills_test.go` passes with an assertion that the skill names every kind in the schema
- [x] 8.2 Teach `plugin/skills/bugfix/SKILL.md` to take a finding from `fuzz/findings.json` and have the verifier commit the counterexample as a regression test in the form the adapter's reference gives; verify each `reference.md` states that form

## 9. Qualification and integration

- [x] 9.1 Add a gated campaign case per language with a bug the fixed `HEAD` seed misses; verify `assure evaluate` passes `VER-ROBUST-FUZZ` on it and `assure fuzz --budget 30s` reports the crasher, in five consecutive runs
- [x] 9.2 In a scratch clone with a user-level manifest, run a campaign that finds a Go crasher, and a second one interrupted partway; verify `git status --porcelain --ignored` is unchanged after each
- [x] 9.3 Run `assure fuzz internal/decode --budget 2m` on this repository; verify it finds the `internal/decode` fuzz targets by coverage and finishes within 3 minutes
- [x] 9.4 Verify `go vet ./...`, `go test -count=1 ./...`, and the gated qualification suite pass

## Workflow follow-up

- Release as the next minor version, `assure` and the three adapters together: `describe` moved from
  protocol 2 to 3, so a mix of old and new binaries does not work. Reinstall all four on each machine.
- Fix a decode bug this change's campaign found, in its own `fix(decode)` commit with a regression test:
  the plain YAML value `<<` (`_: <<`) is rejected with `unsupported YAML tag !!merge`, because `scalar` in
  `internal/decode/decode.go` has no case for that tag. `TestYAMLRoundTripFromBlockSyntax` (finding
  `c8d9f04e685181ae`) and `TestEveryValueHasASourcePosition` (finding `3d34721ed83b051c`) hit it.
- Archive the change, then return to `sensitivity-scan`, whose open questions block its design.
