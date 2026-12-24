# Proposal

## Why

The testing skill tells agents to write properties and lists five invariant shapes: round trips,
equivalence with a simpler model, idempotence, ordering, and "never panics". Code with no oracle
fits none of them. That covers the user's own work: month-end finance pipelines whose figures must
tie out, reconciliations that match records one to one, and Python logic being ported to SQL. The suspicion is that agents
fall back to example tables there, or write generators that rarely produce a valid input. Nobody
has observed it yet, though, and the skill has no evals to check either way. So this change
measures first and writes guidance only for failures it actually sees.

## What Changes

Docs and an eval harness only. No CLI, adapter protocol, schema, or objective changes.

- **Eval scenarios first.** About three tasks, each a small fixture repo with an `assurance.yaml`
  and a prompt asking the `verifier` agent to test one component:
  - **Variance bridge:** a price/volume decomposition with no known-good numbers to check against;
    only its parts tying to the total can be checked.
  - **Reconciliation:** a bank-to-ledger tie-out and a drift report, where duplicate rows and
    one-to-one matching decide correctness.
  - **SQL port:** the same GL mapping in Python and in DuckDB SQL.
  Each scenario lists the behavior expected of the tests the agent writes. One example: the
  tests fail on a seeded bug that example tests miss. Another: a comparison tolerance is stated
  with its reason.
- **A baseline before any text.** Run every scenario against the current skill and record each
  failure: which behavior was missing, and what the agent wrote instead. The baseline decides
  what gets written. A pattern the agent already applies unprompted gets no text.
- **New sections in `plugin/skills/assure-testing/SKILL.md`**, covering only the patterns the
  baseline showed missing. Candidates:
  - metamorphic relations;
  - stateful tests against a model;
  - differential tests against a second implementation or stored reference results;
  - building valid composite inputs by construction, and checking their distribution.

  Each entry is the situation that calls for it, plus any rule assure adds that Claude would
  not apply by default. One such rule: derive a comparison tolerance from the arithmetic's error
  bound and state it beside the assertion. Concept explanations and book citations stay out of
  the skill; `design.md` records the sources.
- **No separate `patterns.md`.** `verifier` skipped it in a smoke run (`design.md` Decision 7).
- **Formal models are unchanged.** "Formal models and differential testing" stays in
  `SKILL.md`: it states assure rules (`FM-LINK`, human-owned `challenge`), and neither baseline
  has a differential failure that would earn it a new section.
- **Adapter `reference.md` files** gain the library API for each pattern the skill keeps, and
  nothing more: rapid, Hypothesis, and fast-check. Each API is checked against the library's
  current docs before it is written. Python's and TypeScript's references already exceed 100
  lines, so each reference gets a table of contents at the top.
- **Rerun and compare.** The scenarios run again with the new text, on Sonnet and Haiku, the two
  models with a baseline.
  The `verifier` agent sets no model, so it runs on whatever the session uses. Text that fixes
  no baseline failure on any model is removed.

## Capabilities

### New Capabilities
None.

### Modified Capabilities
None. This changes agent guidance and adds an eval harness. It changes no behavior assure
enforces, so `.openspec.yaml` sets `skip_specs: true`.

## Impact

- **New:** the eval scenarios and their fixture repos, under `evals/assure-testing/`, outside
  `plugin/` so they don't ship with it.
- **Changed:** `plugin/skills/assure-testing/SKILL.md` and
  `adapters/{go,python,typescript}/assure-adapter-*/reference.md`. Adapters embed `reference.md`,
  so its changes ship with the next adapter build.
- **Tests:** `skills_test.go` requires `assure-testing` to keep pointing at `assure reference`.
  It also requires the pattern sections to stay inline in `SKILL.md`.
- **Cost:** each eval run is an agent session per scenario per model, about nine. They run by
  hand when the skill changes, not in CI.
- **Domain:** scenarios use generic fixtures. Patterns specific to the financial model stay in
  that repo.
- **Related:** `fuzz-campaign` runs these properties with fresh seeds; stronger properties give
  its campaigns more to find. Neither depends on the other.

## Decided

- **Scenario language:** all Python (user decision, 2026-12-20).
- **Runner and grading:** `claude plugin eval` runs the cases, and a script checks that the
  agent's tests fail on seeded bugs. See `design.md` Decisions 1–2.
