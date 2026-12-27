# assure plugin

Claude Code hooks for repos that adopt assure with an `assurance.yaml`, in the repository or at
the user level. In any other repo the hooks exit immediately and do nothing.

| Event | What happens |
|---|---|
| SessionStart | Injects the level map and applicable objectives |
| Stop | Blocks stopping while changed code fails a fast objective. Each distinct set of failures blocks at most 3 times per session; after that the agent may stop, and every later stop with the same failures warns you instead of blocking. Failures the agent cannot fix (an adapter not on `PATH`, tools not installed, flaky tests that failed and then passed when rerun) warn you on the first stop and never block |

No hook restricts which files the agent edits. The Stop hook is early warning; the verdict is
`assure evaluate`, run locally or in CI.

See [User-level manifests](#user-level-manifests) for using the plugin on a project that has not adopted it.

## Subagents

| Agent | Edits |
|---|---|
| `assure:implementer` | source and config files; generated files at levels C–D |
| `assure:verifier` | test and fuzz-corpus files |
| `assure:pruner` | test and fuzz-corpus files, removing or merging tests on mutation evidence |

The verifier and pruner preload the `assure-testing` skill. The agents are optional helpers: their
prompts say which files each should edit, and nothing enforces it.

## Skills

| Skill | Invoked | What it does |
|---|---|---|
| `assure-testing` | by the model, when it writes tests or reads `assure` output | How tests are written here: properties over examples, fail-first bug fixes, coverage resolutions, reading `assure` output, deterministic simulation, formal models. Points to `assure reference <lang>` for the language detail, which ships inside each adapter |
| `/assure:check` | by you | Runs `assure check --fast`, then offers `assure evaluate` against the merge-base |
| `/assure:bugfix <issue\|seed>` | by you | Verifier writes a failing test, implementer fixes it, fast check passes; you commit with a `fix(<scope>):` subject |
| `audit` | by the model when you ask to audit or harden tests, or `/assure:audit <scope>` | Runs `assure audit` on what you name (down to one function), then walks each finding: pass, act (verifier hardens it), or document (to the file or command destination you configure). You commit hardening tests with a `test(<scope>):` subject, separate from any `fix` commit |

## Fuzz your changes before pushing

`assure fuzz` runs the fuzz and property tests that reach your code, with new random inputs each
time. It changes no verdict and writes nothing to the work tree outside assure's state directory.

1. Fuzz the lines you have not committed yet, for 5 minutes:

   ```sh
   assure fuzz
   ```

   To fuzz every commit on your branch, name the branch it will merge into:

   ```sh
   assure fuzz --merge-base-with origin/main
   ```

   To fuzz code whether or not it changed, name it as you would for `assure audit`:

   ```sh
   assure fuzz internal/decode --budget 2m
   ```

2. Read the line for each target. `ran` means no input failed, `crashed` means one did, `failing`
   means the test was already red, and `not-run` gives the reason. A target with few runs was
   barely tested. If many are `not-run`, raise `--budget` or narrow the scope: when the
   budget cannot hold them all, the targets beside the scoped files run first. Finding the targets
   counts against the budget; a second campaign on the same commit skips it if the work tree is clean.
3. For each crasher, run the `reproduce` command from the findings file, whose path is on the last
   line. The failing input stays in the state directory until you delete it.

4. For each `sensitivity` finding, decide whether the jump is meant to be there. See
   [the next section](#find-jumps-in-a-calculation).

The exit status is 0 even when a target crashed, 1 when a language could not be fuzzed, and 2 for a
usage or manifest error.

## Find jumps in a calculation

A sensitivity target moves each input of a calculation up and down by a small step. `assure fuzz` reports
the steps that change an output the most, which is where a cap, a rounding boundary, or an off-by-one
shows.

1. Write a target beside the calculation, as the "Sensitivity targets" section of the language's reference
   shows:

   ```sh
   assure reference go
   ```

2. Run it by naming the file that holds the calculation:

   ```sh
   assure fuzz internal/fees/fees.go --budget 30s
   ```

3. Read the findings, largest change first:

   ```sh
   jq -r '[.findings[] | select(.kind == "sensitivity")] | sort_by(-(.sensitivity.change // 3))[] | .detail' \
     .assure/state/fuzz/findings.json
   ```

   Each output has up to 3, even when the code is right. A jump is a change far larger than the median.

4. Fix a jump that should not be there. Record one that should in `expected-sensitivity.yaml`, beside
   `coverage-resolutions.yaml`, and the next campaign leaves it out:

   ```yaml
   - path: <the finding's path>
     target: <the finding's target>
     point: below_cap
     input: amount
     direction: up
     output: fee
     max_change: 0.2
     rationale: The fee is capped at 500, so it stops growing here.
     approver: your name
   ```

   A rationale needs at least 20 characters. A change larger than `max_change` is reported again. For a
   step that is meant to fail, write `fails: true` instead of `output` and `max_change`. The summary
   names an entry that no longer matches anything.

## User-level manifests

You can hold your own changes to assure on a project that has not adopted it, such as an
open-source project. The manifest lives under your home directory, and assure writes nothing to
the work tree.

1. Install `assure` and the adapters as in [INSTALL.md](INSTALL.md).
2. In a clone, write the manifest template for the clone's `origin`, then edit the file it names:

   ```sh
   assure init --user
   ```

   The path is `~/.config/assure/repos/<origin>/assurance.yaml`, where `<origin>` is the `origin`
   URL without scheme, user, port, or `.git`: `github.com/org/repo`. Every clone and worktree with
   that origin uses it. To use it for a fork as well, list the fork's URL under `match:`.
   `waivers.yaml`, `coverage-resolutions.yaml`, and `expected-sensitivity.yaml` go beside it. Run state goes under each
   worktree's git directory, at `.git/assure/state/` in the main worktree.

   When the repository has its own `assurance.yaml`, that one is used and assure warns that the
   user-level manifest is ignored.

3. Pin tool versions in an untracked file if you like, such as `mise.local.toml`. An untracked
   pin is listed in the summary and changes no verdict.
4. Commit your work, then run the verdict against the branch you will open the pull request into:

   ```sh
   assure evaluate --merge-base-with upstream/main
   ```

   The changed files are those since your branch forked from `upstream/main`. If the ref does not
   resolve, `git fetch` it first.

To run it on every push, save this as `.git/hooks/pre-push` and make it executable:

```sh
#!/bin/sh
set -e
assure evaluate --merge-base-with upstream/main
```

The hook is a seatbelt, not enforcement. `git push --no-verify` skips it, and so can the agent. It
lives in one clone only, and mutation testing makes each push slow.

A local verdict detects problems after the fact; it does not prevent them.

## Install

Installing `assure` and the plugin, running the verdict in CI, and the release scheme are in
[INSTALL.md](INSTALL.md).

## Declaring a bug fix

Give a fix commit a subject with the Conventional Commits type `fix`:

```
fix(p): off-by-one in Last
```

`assure evaluate` then requires every test the change adds or modifies to fail on the base commit
(`VER-FAIL-ON-BASE`). Any commit between the base and `HEAD` counts; after a squash merge, the
subject is the pull request title.

Pair every fix with a test that reproduces the bug. A fix that changes no test passes
`VER-FAIL-ON-BASE` with a note recommending one; set `require_fix_test: true` in `assurance.yaml`
to make it fail instead.
