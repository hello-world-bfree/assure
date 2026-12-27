---
name: audit
description: >-
  Audit the test strength of existing code with assure audit, changed or not, and walk the
  human through each finding. Use when asked to audit, find weak tests, harden tests, or measure
  how well a service, directory, file, class, or function is tested; or to act on or document
  audit findings.
argument-hint: <service | directory | file | class | function>...
---

# Audit

`assure audit` measures how well existing code is tested and writes findings to the file its
`audit: <count> findings ... in <path>` line names: `.assure/state/audit/findings.json` under a
manifest in the repository, or under the git directory for a user-level manifest. It is
advisory: findings never gate a merge, and the human decides what happens to each one. Input: `$ARGUMENTS`, or whatever the human named.

## 1. Resolve the scope

Turn each thing the human named into `assure audit` scope arguments, relative to the current
directory:

| Named | Scope argument |
|---|---|
| service or directory | its directory path |
| file | its path |
| several files by pattern | a glob, matched against repository-relative paths |
| class or function | `<file>:<start>-<end>`, the inclusive 1-based lines of its definition |

Find a class or function's lines with LSP (document symbols or jump to definition) or, without
LSP, grep for its definition and read to its end. When a name matches more than one definition,
show the candidates and let the human pick. The step is done when every named thing maps to an
argument the human recognises.

## 2. Run the audit

A **broad** scope is a directory, a glob, or `.`. Mutation testing over a broad scope can take
hours (a whole-module run took 1h38m). Before a broad run, tell the human it may take a long
time and ask to proceed; then run it in the background and keep working with the human until it
exits. A file or range runs in the foreground.

```sh
assure audit <scope>...
```

| Exit | Meaning | Do |
|---|---|---|
| 0 | findings written, every language audited | go to step 3 |
| 1 | findings written for some languages; the summary names each one not audited and why | report each not-audited line (a missing adapter or tool the human must install), then go to step 3 |
| 2 | usage or manifest error | report the message; with no manifest, the human runs `assure init --user` for a repository they do not own, or commits the template `assure init` prints as `assurance.yaml` |

## 3. Walk the findings

Read the findings file named by the `audit: ... in <path>` line of the `assure audit` output. To
walk the findings of a campaign, start at this step with the file named by the
`fuzz: ... in <path>` line that ends the `assure fuzz` output.

Report the advisory `scores` (mutation score against the level's threshold) first; a campaign has
none. Then present every finding, grouped by `path`, with its `kind`, `line`, `level`, and
`detail`, where it has them:

- `surviving-mutant`: a change to the code no test noticed.
- `uncovered`: lines no test runs.
- `missing-fuzz`: a parser or input handler with no fuzz target.
- `tests-failing`: tests are red, so audit skipped mutation for that language, or a campaign did not
  fuzz that target.
- `crasher`: an input that makes a fuzz or property target fail. Only `assure fuzz` reports it. Show
  its `target` and `reproduce` too.
- `sensitivity`: a small step in one input that changed an output more than most steps do, or made the
  code fail. Only `assure fuzz` reports it. Show its `target` and `sensitivity` too.

Offer three choices for each finding, or for a group the human treats as one:

- **pass**: record nothing; the human accepts the weakness.
- **act**: harden it, or hand a bug to `/assure:bugfix` (step 4).
- **document**: send it to the configured destination (step 5).

The step is done when every finding has a choice.

## 4. Act

Delegate `surviving-mutant`, `uncovered`, and `missing-fuzz` findings to
`assure:verifier`: give it each finding's `path`, `line`, and `detail`, and ask for tests
that kill the mutant, run the lines, or add the fuzz target. The verifier changes tests only.

A hardening test passes on the current code. When the verifier's test fails because the code is
wrong, the finding is a **bug**, not a weakness. So is a `tests-failing` finding whose failure is
real. Stop hardening that finding and tell the human to run `/assure:bugfix` with the
failing test or input.

A `crasher` is already a bug. Do not send it to the verifier from here: tell the human to run
`/assure:bugfix <finding id>`.

A `sensitivity` finding is a question: did the code mean to jump there? Do not send it to the verifier.
Each campaign reports the 3 largest changes to every output, so most are ordinary.

1. Compare `change` with `median_change`. When they are close, the output changes smoothly there: say so
   and suggest **pass**.
2. When `change` is far larger, or the step has an `error`, read the code between the base point and the
   step, and name the rule that makes the jump, such as a cap or a month end.
3. When a rule explains it, propose an entry for `expected-sensitivity.yaml`, and leave the edit to the
   human. The file sits beside `coverage-resolutions.yaml`. Copy `path` and `target` from the finding, and
   `point`, `input`, `direction`, and `output` from its `sensitivity`. Set `max_change` a little above
   `change`. For an `error`, give `fails: true` in place of `output` and `max_change`:

   ```yaml
   - path: src/fees_sensitivity.py
     target: fees_sensitivity.py
     point: at_cap
     input: amount
     direction: up
     output: fee
     max_change: 0.2
     rationale: The fee is capped at 500, so it stops growing here.
     approver: <the human>
   ```

4. When no rule explains it, or the jump is one step away from where the rule puts it, it is a bug: tell
   the human to run `/assure:bugfix <finding id>`.

Re-run `assure audit` on the hardened findings' files or ranges. The step is done when those
findings are gone from `findings.json`, or the human chose another disposition for the rest, and
every bug has been handed to the human with its `/assure:bugfix` command.

## 5. Document

Read [destinations.md](destinations.md) and send every **document** finding to the destination
configured in `.claude/assure.local.md` (repository), else
`$HOME/.config/assure/audit.yaml` (user), else the default file, skipping any the
destination already holds.

## 6. Hand off

Report what was hardened, documented, passed, and handed to bugfix. Tell the human to commit
hardening tests with a subject typed `test` (`test:` or `test(<scope>):`), separate from any `fix`
commit. Also tell them that when any commit in the evaluated range has a `fix` subject, `assure
evaluate` requires every changed test to fail on the base commit, and a hardening test passes
there; whether to ship hardening and fixes in separate pull requests is theirs to decide. Leave the
commit to the human.
