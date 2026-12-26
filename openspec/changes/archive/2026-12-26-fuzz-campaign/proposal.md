# Proposal

## Why

Every fuzz and property target assure runs today uses a seed derived from the `HEAD` commit. That
keeps the verdict reproducible, but each commit explores the same few inputs, so a target that
passes once keeps passing and finds nothing new. To harden code before pushing it, the targets
need to run with fresh inputs for a fixed amount of time, and any input that breaks one needs to
reach a bug fix.

## What Changes

- New command `assure fuzz [scope]... [--budget <duration>]`. Scope arguments are the same as
  `assure audit`'s. With none, the scope is the changed set. The default budget is 5 minutes.
- The command is **advisory**. It never contributes to `assure evaluate`, `check`, or the Stop
  hook. Campaign inputs are random on purpose, so a campaign result cannot be part of a
  deterministic verdict.
- **Targets are discovered by coverage, not filename.** A campaign runs every fuzz or property
  target that executes a line in the scope. Today's convention pairs a target with a source file by
  name (`test_<stem>_fuzz.py`, `<stem>.fuzz.test.ts`), and that misses system-level properties. A
  property that runs a whole pipeline belongs to no single source file, yet it is often the
  strongest pressure on every stage it runs. The filename convention stays as the fallback when
  coverage is unavailable. Coverage is cached by commit while the work tree is clean.
- **The budget is time, not example count.** It is split evenly between languages, and each
  language's part evenly between targets. Every target reports how much it ran, so one that ran only
  a handful of examples is visible as weak pressure, not counted as a pass.
- **The work tree is never written.** Failing inputs are saved in assure's state directory. They
  move into the tree only during `/assure:bugfix`, as that fix's regression test.
- Each failure is reported as an audit finding of a new kind, `crasher`, with the target, the
  counterexample, the saved input or seed, and a command that reproduces it. The audit skill's walk
  and `/assure:bugfix` handle it without a new workflow.
- **BREAKING (adapter protocol):** a new adapter subcommand `campaign`, and a `describe` field
  advertising it, which moves the `describe` protocol from 2 to 3. Released as a minor version
  bump, with all three in-tree adapters updated in the same release.

Out of scope: sensitivity targets, which are now the change `sensitivity-scan`, and sharing the
budget with mutation testing, which `harden-skill` decides by passing its own `--budget`.

## Capabilities

### New Capabilities
- `fuzz-campaign`: running fuzz and property targets with fresh inputs for a fixed time, finding
  those targets by coverage, saving and reporting the inputs that fail, and the guarantees that a
  campaign affects neither a verdict nor the work tree.

### Modified Capabilities
None. `manifest-discovery` already places run state for both kinds of manifest.

## Impact

- **Code:** a new `cmd/assure` command; orchestration in `internal/app`, reusing `ResolveScope` and
  the audit findings writer; the subcommand client in `internal/adapterproto`; a `campaign.go` in
  each adapter.
- **Schemas:** new `adapter-campaign`; new fields in `adapter-describe` and `audit-findings`.
- **Skills:** `audit` learns the `crasher` kind. `bugfix` learns to take a saved crasher.
- **Docs:** `plugin/README.md`, each adapter's `reference.md`, and the command list in `CHARTER.md`.
- **Unchanged:** `ci/fuzz-nightly.sh`. It needs only `go`, `git`, `gh`, and `jq`, and it files
  issues.
- **Qualification:** each language gains a seeded bug that the fixed `HEAD` seed misses and a
  campaign finds.
