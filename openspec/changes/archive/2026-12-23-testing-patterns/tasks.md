# Tasks

## 1. Spike: confirm harness behavior (design Decision 2)

- [x] 1.1 Write a throwaway case in the scratchpad whose `scaffold.sh` writes a marker file, and run it with `--scaffold --keep-temp --json --runs 1`. Record whether the agent's cwd is the scaffold output and whether `--json` gives each run's workspace path. Verify: both answers are written in `evals/assure-testing/README.md` § Harness notes, quoting the observed output.
- [x] 1.2 Run the same case from `evals/assure-testing/` at the repo root, with `plugins:` pointing at `plugin/`. Ask the agent to list available agents. Record whether a root eval directory works and whether `verifier` is registered. Verify: § Harness notes says which fallbacks from design Decisions 3 and 5 apply, if any.
- [x] 1.3 If workspaces can't be recovered, stop and amend `design.md` Decision 1 to use the custom `claude -p` runner before going on. Verify: `design.md` names the runner that 2.x builds on.

## 2. Harness scaffolding

- [x] 2.1 Write `evals/assure-testing/setup.sh`: build one shared venv (pytest, hypothesis, pandas, duckdb) and check that `assure` and `assure-adapter-python` are on `PATH`. Verify: running it twice succeeds, and the second run is a no-op.
- [x] 2.2 Add `evals/assure-testing/results/` to `.gitignore`. Verify: `git status` doesn't list a results directory after a run.
- [x] 2.3 Write `grade.sh`. For each kept workspace and scenario, it runs the agent's tests on the clean fixture, then on each `bugs/*.patch` applied to a fresh copy, and prints per-run kills as `killed/seeded`. It reads workspace files only, nothing from the harness's result format beyond the paths. Verify: on a hand-made workspace whose test catches exactly one bug, it prints `1/<n>`; on one whose test fails on the clean fixture, it reports the run invalid.

## 3. Scenarios (design Decision 4)

Each scenario is done when its fixture's example test passes on the clean code and on every bug,
and a hand-written reference test, kept outside the fixture, kills every bug under `grade.sh`.
The second check proves each bug is catchable.

- [x] 3.1 `variance-bridge`: a price/volume bridge fixture; bugs for a skipped no-forecast cohort, volume at actual price, and per-cohort rounding; an `llm` tie-out grader. Verify: the scenario's done condition.
- [x] 3.2 `recon-tie`: a bank-to-ledger tie-out and drift fixture; bugs for ledger-side exception amounts truncated instead of rounded, a row matched twice in the amount-only pass, and drift collapsing identical exceptions; an `llm` grader for repeated rows or whole-input relations. Verify: the scenario's done condition.
- [x] 3.3 `sql-port`: department totals in Python and DuckDB SQL; bugs for an unblanked NULL, an untrimmed value, and a duplicate-code join fan-out; `llm` graders for a stated cent tolerance and for messy inputs. Verify: the scenario's done condition.
- [x] 3.4 Each `prompt.md` asks for tests in a user's words and names no pattern, asks for `assure:verifier` to write them, and each case adds a `tool_used: Agent` grader with `input_match: verifier` (design Decision 5). Verify: a grep over all three `prompt.md` files for metamorphic, stateful, differential, oracle, and tolerance finds nothing.
- [x] 3.5 Calibrate: run one scenario on Sonnet with the current skill, `--runs 3`. Adjust how subtle its bugs are until the bug-kill scores aren't all 0 or all 1. Verify: the recorded scores in § Harness notes show spread.

## 4. Baseline (before any skill text changes)

- [x] 4.1 Run all three scenarios: Sonnet, `--runs 3`, `--ablation none`, `--max-cost-usd` set, then `grade.sh`. Verify: `evals/assure-testing/baseline.md` exists with scores per scenario and run, the git SHA of `plugin/skills/assure-testing/`, and the cost.
- [x] 4.2 For each failure, write in `baseline.md` what the agent wrote instead and which pattern would have caught the bug. Verify: every bug left unkilled in 4.1 has a note.

## 5. Skill text (only for baseline failures)

- [x] 5.1 Write the patterns into `plugin/skills/assure-testing/SKILL.md`, with one section per pattern that 4.2 showed missing. Each entry gives its trigger and any assure-specific rule, phrased as the target behavior; it has no concept exposition and no citations. "Formal models and differential testing" stays in `SKILL.md` (user decision 2026-12-22: no baseline has a differential failure). Verify: `design.md` Decision 7 maps each section to its `baseline.md` failure, and no example uses a scenario's domain or a seeded bug's trigger.
- [x] 5.2 Retire the separate `patterns.md` (user decision 2026-12-22, `design.md` Decision 7). Verify: the file is gone and `SKILL.md` links no sibling file.
- [x] 5.3 Add a test to `skills_test.go` that `SKILL.md` holds both sections and links no sibling file. Verify: `go test ./...` passes, and the test fails when a section is removed or a link is added.
- [x] 5.4 Add the Hypothesis, pandas, and DuckDB APIs for each kept pattern to Python's `reference.md`, each checked against current docs (lp-mcp), plus a table of contents at the top. Verify: every API added has a verified-against URL recorded in the commit body, and the adapter's tests pass.
- [x] 5.5 Mirror the kept patterns' APIs into the Go (rapid) and TypeScript (fast-check) references, each docs-checked, plus tables of contents and a note that evals don't cover them. Verify: as in 5.4, plus `go test ./...` in each adapter.

## 6. After-run and pruning

- [x] 6.1 Run all three scenarios on Sonnet and Haiku, `--runs 3`, then `grade.sh`. Opus is dropped: it has no baseline, so it cannot show a pattern scoring better than baseline. Verify: `evals/assure-testing/after.md` has scores next to the baseline, per model.
- [x] 6.2 Remove every pattern section in `SKILL.md` (and its reference APIs) whose target bugs score no better on any model than at baseline, then rerun the affected scenario once on Sonnet. Verify: `after.md` lists each removal with its scores.
- [x] 6.3 Record the eval workflow in `evals/assure-testing/README.md` as a how-to: setup, run, grade, compare. Verify: following it from a clean checkout reproduces a single-scenario run.

## Workflow follow-up

- Archive the change once 6.x is done and the user has reviewed `after.md`.
- If the pruned text shrinks to nothing, record that finding in `baseline.md` and archive anyway.
  The harness is still the deliverable.
