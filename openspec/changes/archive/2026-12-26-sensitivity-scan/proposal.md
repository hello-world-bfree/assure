# Proposal

## Why

Some code has no invariant that fails outright, yet hides bugs where a small input change produces
an outsized output change. A wrong window boundary or an off-by-one period shows up this way.
Fuzz and property targets miss these bugs, because no single output is wrong enough to fail an
assertion.

## What Changes

- A repository declares **sensitivity targets**, which assure cannot infer since it has no domain
  knowledge. A target names:
  - the base points, such as named scenarios;
  - the numeric inputs to perturb, with a step for each;
  - the scalar outputs to watch.
- An adapter steps each input up and down by its step around each base point and reports the output
  change.
- The core ranks the changes by relative size and reports the largest as findings of a new
  advisory kind, `sensitivity`, naming the input, base point, step, and output change.
- A `sensitivity` finding never fails anything. Real discontinuities exist, such as caps, floors,
  and windows. The human records a finding as expected or digs in.
- The scan runs inside an `assure fuzz` campaign's budget.
- **BREAKING (adapter protocol):** the `campaign` response gains sensitivity results, and
  `describe` advertises support for them.

## Decisions

The user settled these on 2026-12-26; design.md has the reasons.

- **Declaration:** a per-language file convention, such as `*_sensitivity.py`.
- **Ranking:** the 3 largest changes per output.
- **Expected changes:** a checked-in, human-approved `expected-sensitivity.yaml` beside
  `coverage-resolutions.yaml`.

## Capabilities

### New Capabilities
- `sensitivity-scan`: declaring sensitivity targets, perturbing their inputs, ranking the output
  changes, recording an expected discontinuity, and the guarantee that results never affect a
  verdict.

### Modified Capabilities
- `fuzz-campaign`: a campaign also runs sensitivity targets within its budget.

## Impact

- **Code:** each adapter's `campaign` subcommand, the ranking in `internal/app`, the
  `adapter-campaign`, `adapter-describe`, and `audit-findings` schemas, and a schema for the
  declaration.
- **Skills:** `audit` learns the `sensitivity` kind.
- **Depends on:** `fuzz-campaign`, which adds the command, the budget, and the `campaign`
  subcommand. Split from it on 2026-12-24 because crasher campaigns work without it.
