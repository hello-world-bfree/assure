# Design

## Context

See `proposal.md` § Why. Constraints that shape the approach:

- `claude plugin eval` (this build's `--help` and its embedded reference; no public docs page
  exists) runs cases written as `prompt.md` plus `graders/*.md`, with an optional `case.yaml`.
  - **Grader types:** `regex`, `tool_used`, `tool_order`, `file_exists`, `llm` (a Haiku judge,
    2 of 3 votes), and `baseline`. None runs a command or reads an exit code, so "the agent's
    tests fail on a seeded bug" cannot be graded inside the harness.
  - **Fixtures:** they reach a case only through `scaffold_script`, which runs only with
    `--scaffold`.
  - **Flags:** `--keep-temp` keeps the workspaces, `--model` sets the model for every case,
    `--runs` defaults to 3, and `--ablation none` turns off the no-plugin arm.
  - **Confirmed by the spike** (`evals/assure-testing/README.md` § Harness notes): the agent's
    working directory is the scaffold output; a root eval directory works when the repo root is
    the target; `verifier` is registered; workspaces are recoverable from `tracePath`; and Bash
    cases need a working sandbox.
- The `verifier` agent preloads `assure-testing` through its `skills:` frontmatter. The main agent
  reaches the same text by invoking the skill.
- The skill's guidance tells the agent to run `assure classify` and `assure reference`, so the
  `assure` binary and the Python adapter must be on the eval's `PATH`.
- Scenarios are Python (user decision). Their tests need pytest, Hypothesis, pandas, and DuckDB.

## Goals / Non-Goals

**Goals:**
- A repeatable measurement of whether the agent's tests catch the bug classes each pattern exists
  for. The measurement is mechanical wherever a mechanical check exists.
- A recorded baseline for the current skill, made before any skill text changes.

**Non-Goals:**
- Running evals in CI. They run by hand when `assure-testing` changes.
- Eval-testing the Go and TypeScript references. Their additions mirror whatever patterns the
  Python evals keep (Decision 7).
- Testing the `harden-skill` or `fuzz-campaign` flows.

## Decisions

### 1. Grading in two layers: the harness for behavior, a script for bug-kill

`claude plugin eval` runs each case and grades what it can see: the transcript, the files the
agent created, and which tools it used. Then `evals/assure-testing/grade.sh` reads the workspaces
kept by `--keep-temp` and does the mechanical check. Each scenario ships **seeded bugs**: patches
to the fixture's source, kept out of the agent's workspace. For each workspace, the script:

1. runs the agent's tests on the unpatched fixture, which must pass;
2. applies each bug patch to a fresh copy and reruns the tests, which must fail;
3. scores the bugs killed out of the bugs seeded, per scenario, run, and model.

This is mutation testing with hand-written mutants. Each mutant is a bug from the class the
pattern targets, and example tests miss it by design.

*Alternatives:*
- **Grading with `llm` alone:** a judge can say a stateful test looks right, but not that it
  catches a ledger row matched twice. Rejected as the primary signal; kept for the criteria that have no
  mechanical form (Decision 4).
- **A custom runner** (`claude -p` per scenario, then grading): full control, but it rebuilds
  workspace setup, model selection, repeated runs, and the report. Kept as the fallback if the
  spike (Decision 2) fails.
- **assure's own mutation (`VER-MUTATION-CHANGED`):** its mutants are syntactic and random. They
  don't target the bug classes, so a high kill rate wouldn't show the pattern was applied.

### 2. A spike before anything else

The unconfirmed harness behaviors decide where files go, so the first task is a throwaway case.
It checks:

- the workspace layout under `--keep-temp`, and whether the cwd is the scaffold output;
- whether `--json` reports each run's workspace path, which `grade.sh` needs;
- an eval directory at the repo root reached through a `plugins:` path;
- whether `verifier` is registered.

If any check fails, Decisions 3 and 5 take their stated fallbacks. Decision 1 falls back to the
custom runner only if workspaces can't be recovered at all.

### 3. Layout

```
evals/assure-testing/
  setup.sh                  build a shared venv once (pytest, hypothesis, pandas, duckdb)
  grade.sh                  bug-kill grading over kept workspaces
  baseline.md               recorded baseline: scores and failure notes, committed
  <scenario>/
    prompt.md               task + frontmatter (allowed_tools, max_turns, timeout)
    case.yaml               name, scaffold_script
    scaffold.sh             copy fixture/ into the workspace, link the venv
    fixture/                assurance.yaml, src/, an existing example test
    bugs/*.patch            seeded bugs, never copied into the workspace
    graders/*.md            regex / tool_used / llm graders
  results/                  gitignored
```

It sits at the repo root, outside `plugin/`, so marketplace installs don't ship it. *Fallback if
the spike shows the eval directory must sit under the plugin:* `plugin/evals/`, accepting that
the files ship.

### 4. Three scenarios, each with seeded bugs and harness graders

The scenarios are modelled on the user's finance pipelines (budget-vs-actual bridges, bank
reconciliation, Python-to-SQL ports) as small synthetic code. No code, account, or mapping is
copied from them.

| Scenario | Fixture | Seeded bugs (each missed by the fixture's example test) | Harness graders |
|---|---|---|---|
| `variance-bridge` | a price/volume/interaction bridge from forecast to actual subscription cash, by platform | a cohort with no forecast skipped; volume priced at actual price; components rounded per cohort | `llm`: components tie to the total within stated cents, over generated inputs |
| `recon-tie` | a bank-statement-to-cash-ledger tie-out and a drift report against the finalized tie-out | ledger-side exception amounts truncated to the cent instead of rounded; a ledger row matched twice in the amount-only pass; drift collapses identical exceptions | `llm`: generated inputs with repeated rows, or a relation such as every row matched or excepted once |
| `sql-port` | department totals for GL lines in Python and in DuckDB SQL | NULL department not blanked; value not trimmed; duplicate code rows fan out the join; `\v` and `\f` not trimmed; rule 3 tried before rule 2 (the last two added after the baseline; see `baseline.md` § Hardening) | `llm`: SQL compared with Python on generated inputs, within stated cents; `llm`: inputs include blanks, stray whitespace, duplicate codes |

Every scenario also gets a `tool_used: Agent` grader with `input_match: verifier`, which shows
the work was delegated. `verifier` preloads `assure-testing` through its `skills:` frontmatter, so
delegation is what loads the skill; a `tool_used: Skill` grader would see no call (Decision 5).
Each scenario's fixture's example test passes on both the clean code and every bug,
so a run that only extends that example test scores zero bug-kills.

The prompt asks for tests the way a user would ("have verifier write tests for `src/recon.py`") and never
names a pattern. Naming one would measure the prompt, not the skill.

### 5. Cases delegate to `verifier`, and the skill is the variable

The spike showed plugin agents are registered during a run (`assure:verifier` in the trace's
`init` event; see `evals/assure-testing/README.md` § Harness notes). Each prompt asks the main
agent to have `assure:verifier` write the tests, with `Agent` allowed, which matches real use at
levels A and B. The variable under test is still the skill's text, which `verifier` preloads.

Naming the agent in the prompt doesn't break Decision 4's rule against naming a pattern: it says
who writes the tests, not how.

*Rejected:* prompting the main agent with `Skill` allowed. It was the plan while registration was
unconfirmed, but it measures a path real use doesn't take.

### 6. Run plan and cost

| Run | Skill | Models | Runs | Sessions |
|---|---|---|---|---|
| Baseline | current `SKILL.md` | Sonnet, Haiku | 3 | 18 |
| After | new text | Sonnet, Haiku | 3 | 18 |

- Both runs use `--ablation none`: the comparison is old text against new, not plugin against no
  plugin.
- Each run sets `--max-cost-usd`.
- `baseline.md` records the baseline's scores and, for each failure, what the agent wrote
  instead. Decision 7 maps each skill section to the baseline failure it targets. Text that
  improves no score on any model is removed (`proposal.md`).
- Three runs per cell because one run can't tell a change apart from sampling variance.

### 7. What ships where

- The patterns live in `SKILL.md`, language-neutral, one section per pattern with a baseline
  failure behind it:

  | Section | Baseline failure (`baseline.md`) |
  |---|---|
  | Generators reach every case of the documented rule | Sonnet `sql-port` runs 2 and 3; Haiku `recon-tie` runs 1 and 2, `sql-port` runs 1 and 3 |
  | Assertions come from the documentation | Haiku `recon-tie` runs 1–3, six invalid tests |

  *Rejected:* a separate `patterns.md` linked from `SKILL.md`. In a Sonnet smoke run on
  2026-12-22, `verifier` had the skill's directory and the pointer but never opened the file, and
  missed `bare_before_value`. Preloading injects only `SKILL.md`, and reading the plugin's
  directory from another repo can need a permission `verifier` lacks.
- Examples in the skill and references use domains no scenario uses (routes, SKUs, durations).
  The first drafts showed a seeded bug's trigger, so a better score could have meant copying.
- Python's `reference.md` gets the Hypothesis and pandas/DuckDB APIs those patterns use.
- Go's and TypeScript's references get the matching rapid and fast-check APIs. These are checked
  against current docs but not covered by evals (see Risks).
- `skills_test.go` checks that `SKILL.md` holds both sections and links no sibling file.

## Risks / Trade-offs

- **The fixtures are too easy or too hard,** so every run scores 0 or 1 and the comparison shows
  nothing. → The spike runs one scenario at baseline first. Tune bug subtlety until scores
  spread, before recording `baseline.md`.
- **Seeded bugs can be caught by luck:** an incidental assertion kills a lookahead bug without
  any metamorphic property. → The harness graders check that the pattern is present, and
  `baseline.md` reads the bug-kill score together with them.
- **The Go and TypeScript additions have no eval.** → They contain only API facts for patterns the
  Python evals proved. Note it in each reference's table of contents, and add a per-language
  scenario if one of those references grows.
- **`claude plugin eval` has no public docs and may change.** → `grade.sh` depends only on the
  workspace files, not on the harness's result format, beyond finding the workspace paths.
- **Fixtures lean toward the user's financial model.** → Keep them generic: balances, flows, and
  aggregations, with no accounting terms (`proposal.md` § Impact).
- **Cost:** 36 agent sessions plus judge calls. → `--max-cost-usd` on each run; the baseline uses
  one model.
