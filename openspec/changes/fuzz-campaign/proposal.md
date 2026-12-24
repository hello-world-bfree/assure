# Proposal

## Why

Every fuzz and property target assure runs today uses a seed derived from the `HEAD` commit. That
keeps the verdict reproducible, but each commit explores the same few inputs, so a target that
passes once keeps passing and finds nothing new. To harden code before pushing it, the targets
need to run with fresh inputs for a fixed amount of time, and any input that breaks one needs to
reach a bug fix. A failing fuzz input is a bug by definition, so this finds bugs more reliably than
any other check assure could add.

## What Changes

- New command `assure fuzz [scope]... --budget <duration>`. Scope arguments are the same as
  `assure audit`'s, and the default scope is the changed set. It runs every fuzz and property
  target that covers the scope until the budget runs out, then writes its findings.
- The command is **advisory**. It never contributes to `assure evaluate`, `check`, or the Stop
  hook. Campaign inputs are random on purpose, so a campaign result cannot be part of a
  deterministic verdict.
- **Target discovery is by coverage, not filename.** A campaign runs every fuzz or property target
  whose coverage includes a line in the scope. Today's convention pairs a target with a source
  file by name (`test_<stem>_fuzz.py`, `<stem>.fuzz.test.ts`), and that misses system-level
  properties. For example, a property that runs a whole pipeline and asserts on its output
  belongs to no single source file, yet it is often the strongest pressure on every stage it
  runs. Adapters find candidate targets from coverage gathered with each target's fixed seed.
  The filename convention stays only as the fallback when coverage is unavailable.
- **The budget is set in time, not example count.** When one example is expensive (a full
  pipeline run), the adapter turns off per-example deadlines (Hypothesis `deadline=None`) and
  keeps generating examples until the target's share of the budget runs out. A fixed
  `max_examples` would either stop early or overrun. Each finding records how many examples a
  target completed, so a target that ran only a handful is visible as weak pressure, not counted
  as a pass.
- New adapter subcommand `campaign --scope <file> --budget <duration> --out <dir>`. An adapter
  lists support for it in `describe`, and assure skips languages whose adapter doesn't. The core
  splits the budget between languages; each adapter decides how to search within its share:
  - **Go:** `go test -fuzz=^FuzzX$ -fuzztime=<share>` per native fuzz target, which is
    coverage-guided, plus `pgregory.net/rapid` properties run with fresh `RAPID_SEED` values and
    a higher check count.
  - **Python:** Hypothesis properties run with fresh seeds and a higher `max_examples`.
  - **TypeScript:** fast-check properties run with fresh `ASSURE_SEED` values and a higher
    `numRuns`.
- Each failure an adapter reports includes:
  - the target;
  - the seed or crasher file;
  - the shrunk counterexample;
  - a command that reproduces the failure deterministically.
- Findings use the audit findings format, with a new kind `crasher`. So the audit skill's walk
  (pass, act, document) and `/assure:bugfix <seed>` handle campaign output without a new
  workflow.
- **Sensitivity scan, an advisory finding kind `sensitivity`.** Some code has no invariant that
  fails outright, yet hides bugs where a small input change produces an outsized output change.
  A wrong window boundary or an off-by-one period shows up this way. The repository declares
  **sensitivity targets**, which assure cannot infer since it has no domain knowledge. A target
  names:
  - the base points, such as named scenarios;
  - the numeric inputs to perturb, with a step for each;
  - the scalar outputs to watch.

  The adapter steps each input up and down by its step around each base point and reports the
  output change. The core ranks the changes by relative size and reports the largest as
  `sensitivity` findings, naming the input, base point, step, and output change. Real
  discontinuities exist, such as caps, floors, and windows, so a `sensitivity` finding never
  fails anything. It is a place to look, and the human records it as expected or digs in. A scan
  runs inside the campaign budget.
- **BREAKING (adapter protocol):** adds the `campaign` subcommand, the sensitivity-target
  results in its response, and a `describe` field advertising both. Released as a minor version bump, with all three in-tree adapters updated in the
  same release.

## Open questions

- **Splitting the budget across targets:** an even split is simple. Weighting toward targets
  that exercise changed lines finds more bugs, but needs coverage data before the campaign
  starts.
- **Where Go crashers go:** `go test -fuzz` writes crashers to `testdata/fuzz/<Target>/` in the
  work tree. There they replay in every `go test` and serve as the regression test, but they
  dirty a team repo until the fix is committed. The alternative is to copy them into the state
  directory and move them into the tree only during `/assure:bugfix`.
- **Sharing time with mutation:** the planned `/assure:harden` skill has a 5–15 minute window and
  also runs mutation on the changed lines. It may need to divide that window between fuzzing and
  mutation rather than give fuzzing all of it. This mainly affects `harden-skill`, but it decides
  what budget `assure fuzz` should default to.
- **How sensitivity targets are declared:** a per-language convention such as a
  `*_sensitivity.py` file exposing base points, inputs, steps, and outputs, or a manifest block
  naming an entry point. Either way the adapter needs a way to call the code with one input
  overridden.
- **Ranking sensitivity findings:** report the top N per output, or every change above a ratio
  set in the manifest. Thresholds belong to the core or the manifest, never to adapters.
  Recording a finding as expected also needs a home that survives reruns, like a coverage
  resolution, so the same known kink isn't reported on every run.
- **Coverage-based discovery cost:** gathering per-target coverage on every campaign adds a
  fixed-seed run of each candidate target first. It may be worth caching that coverage by commit.

## Capabilities

### New Capabilities
- `fuzz-campaign`: running fuzz and property targets with fresh inputs for a fixed time, target
  discovery by coverage, time-based example budgets, the adapter `campaign` subcommand and its
  response, the `crasher` and `sensitivity` findings, sensitivity targets, and the guarantee that
  campaign results never affect a verdict.

### Modified Capabilities
None. The project has no specs yet.

## Impact

- **Code:**
  - New `cmd/assure` command.
  - `internal/app`: the campaign orchestration, reusing `ResolveScope` and the audit findings
    writer.
  - `internal/adapterproto`: the new subcommand client.
  - `schemas/`: a new `adapter-campaign` schema, a `describe` field, and the `crasher` and `sensitivity` kinds in
    `audit-findings`.
  - Each adapter: a new `campaign.go`.
- **Skills:** `audit` learns the `crasher` kind. `bugfix` already accepts a failing seed;
  confirm its corpus step handles Go crasher files.
- **Depends on:** `user-manifest-overlay`, so that campaigns run in team repos without changing
  their trees. That matters most for where Go crashers land.
- **Qualification:** each adapter's qualification fixtures gain a seeded bug that only a
  campaign finds, since the fixed `HEAD` seed misses it.
