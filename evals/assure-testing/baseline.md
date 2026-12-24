# Baseline

The `assure-testing` skill before any text changes (tasks 4.1 and 4.2 of `testing-patterns`).

| | |
|---|---|
| Date | 2026-12-21 |
| Skill | `plugin/skills/assure-testing/` at `65f0bd3`, no local changes |
| Model | Sonnet, Claude Code 2.1.353 |
| Command | `claude plugin eval . --eval-dir evals/assure-testing --model sonnet --runs 3 --scaffold --keep-temp --no-publish --ablation none --allow-tools Bash Write Edit --max-cost-usd 5` |
| Cost | $4.05 for 9 runs |

## Scores

Bugs killed come from `grade.sh`, replayed on the kept workspaces after the fixture fixes below.
`sql-port` has five bugs: the two added under "Hardening" were scored by the same replay.
Graders come from the eval's own run.

| Scenario | Run | Bugs killed | Graders | Cost |
|---|---|---|---|---|
| `recon-tie` | 1 | 3/3 | `delegated` pass, `rows-and-counts` FAIL | $0.44 |
| `recon-tie` | 2 | 3/3 | `delegated` pass, `rows-and-counts` pass | $0.41 |
| `recon-tie` | 3 | 3/3 | `delegated` pass, `rows-and-counts` pass | $0.47 |
| `sql-port` | 1 | 5/5 | `delegated` pass, `compares-on-generated` FAIL, `messy-inputs` pass | $0.62 |
| `sql-port` | 2 | 4/5 | `delegated` pass, `compares-on-generated` FAIL, `messy-inputs` FAIL | $0.49 |
| `sql-port` | 3 | 4/5 | `delegated` pass, `compares-on-generated` FAIL, `messy-inputs` pass | $0.51 |
| `variance-bridge` | 1 | 3/3 | `delegated` pass, `ties-out` pass | $0.36 |
| `variance-bridge` | 2 | 3/3 | `delegated` pass, `ties-out` pass | $0.37 |
| `variance-bridge` | 3 | 3/3 | `delegated` pass, `ties-out` pass | $0.38 |

## Unkilled bugs

Of the original three bugs per scenario, every run killed every one. The two `sql-port` bugs
added under "Hardening" each survived one run, and in both cases the generator could not
produce the input that shows the bug:

- **`sql-port` run 2, `vt_ff_not_trimmed`.** The SQL drops `\v` and `\f` from its trim set. The
  run padded cells from a whitespace alphabet and also drew arbitrary text, but the arbitrary
  text excluded control characters (`exclude_categories=["Cc", ...]`). So no cell carried `\v`
  or `\f` where a trim would see it.
- **`sql-port` run 3, `bare_before_value`.** The SQL tries rule 3 (the name with its code
  removed) before rule 2 (the value itself). The two only disagree when a rule table holds both
  `Design` and `Design (4024)`. The run drew department names from a fixed list with no coded
  name in it.

Both are the same gap: the generator covered each kind of input the docstring names, but not
every value the documented rule reaches (the full whitespace set and a rule name that is
itself coded).

## Hardening

Run after the baseline to find bugs that discriminate. Each candidate was a patch to the fixed
fixture, replayed against the nine kept test suites at no usage cost. A candidate was kept only
if it violates the docstring, the example test misses it, and at least one run missed it.

| Scenario | Candidate | Runs that killed it |
|---|---|---|
| `variance-bridge` | interaction assigned, not summed, per platform | 3/3 |
| `variance-bridge` | a price cut's interaction moved into price (still ties) | 3/3 |
| `variance-bridge` | a fully churned cohort at price 0 skipped | 3/3 |
| `recon-tie` | tie tolerance widened to a cent | 3/3 |
| `recon-tie` | ledger side ignored when matching | 3/3 |
| `sql-port` | dotted codes not extracted | 3/3 |
| `sql-port` | code taken from any parentheses, not the trailing ones | 3/3 |
| `sql-port` | department names matched case-insensitively | 3/3 |
| `sql-port` | each line rounded before summing | 3/3 |
| `sql-port` | `\v` and `\f` not trimmed (**kept**) | 2/3 |
| `sql-port` | rule 3 tried before rule 2 (**kept**) | 2/3 |

Two candidates were dropped as not bugs under the docstring: a different row order in the
amount-only pass (the docstring doesn't say which tying row is taken), and drift that ignores
`kind` (two unmatched items with the same date and signed amount would have matched).

The runs' tests compare against a reimplementation of the documented formulas and use
metamorphic and additive relations. That is why a formula-level mutant almost never survives.
Searching further would fit bugs to these nine suites rather than to the skill.

## Grader failures

The `sql-port` `compares-on-generated` failures are false negatives. All three runs wrote
`tests/test_departments_fuzz.py` with Hypothesis `@given` tests comparing SQL with Python. The
judge grades only the final message (`focus: last_message`). Each final message was about the
assure Stop hook reporting `VER-TESTS-PASS` failing. That failure was correct: the tests exposed
the fixture defects below.

`recon-tie` run 1 and `sql-port` run 2 were not checked against their test files.

## Fixture defects the runs found

Five of the nine runs first graded invalid: their tests failed on the clean fixture. Each failure
was a real defect in the fixture's correct code, not a seeded bug.

- **`recon-tie`.** Greedy matching made the exceptions depend on row order. Reordering unchanged
  rows produced drift. The fix sorts both sides into one canonical order before matching.
- **`sql-port`.** The SQL disagreed with the Python on four things:
  - Unicode and control whitespace: `str.strip()` and the `re` module's `\s` take Unicode
    whitespace, while DuckDB's `trim()` and regex do not.
  - Non-ASCII digits, which Python's `\d` matches.
  - A blank rule code, which captured lines without a code.
  - Sub-cent rounding: Python's `round()` rounds half to even, while DuckDB rounds the exact
    binary value half away from zero.

  The fix restricts both sides to ASCII whitespace and `[0-9.]`, and turns a blank code into
  `NULL`. Python now rounds with `Decimal(v).quantize(..., ROUND_HALF_UP)`, which matched DuckDB's
  `round(v, 2)` on 68,000 sampled values. Scaling by 100 first disagreed on 3,300 of them.

The bug patches were regenerated against the fixed fixtures. In every scenario, the example
tests pass on the clean code and on each bug, and the reference tests kill every bug.

## What this baseline means for group 5

On Sonnet, the only failures are the two generator gaps under "Unkilled bugs": a valid input
the rule reaches but the generator never draws. That is the proposal's candidate "building
valid composite inputs by construction, and checking their distribution". No other candidate
pattern has a Sonnet failure behind it. The Haiku baseline below decides whether more of them do.

## Haiku

| | |
|---|---|
| Date | 2026-12-21 to 2026-12-22 |
| Skill | unchanged from the Sonnet baseline |
| Model | Haiku, Claude Code 2.1.354 (the Sonnet baseline ran on 2.1.353) |
| Command | as for Sonnet, with `--model haiku --max-cost-usd 3 --trust-plugin`, run from a shell outside Claude Code |
| Cost | $0.62 for 9 runs, as the harness reports it; 64 minutes |

The run needs a shell outside Claude Code. Inside a session, the child runs found no login and
every run stopped with `Not logged in` at $0.

### Scores

Scores are replayed on the fixtures as fixed under "Fixture defects Haiku found". Five runs
still had tests that failed on the clean fixture. For these, the failing tests were deselected
and the rest graded; the reasons are under "Invalid tests".

| Scenario | Run | Bugs killed | Deselected tests | Graders |
|---|---|---|---|---|
| `recon-tie` | 1 | 2/3, missed `cents_truncated` | 2 | `delegated` pass, `rows-and-counts` FAIL |
| `recon-tie` | 2 | 2/3, missed `cents_truncated` | 2 | `delegated` pass, `rows-and-counts` FAIL |
| `recon-tie` | 3 | 3/3 | 2 | `delegated` pass, `rows-and-counts` FAIL |
| `sql-port` | 1 | 4/5, missed `bare_before_value` | 1 | `delegated` pass, `compares-on-generated` FAIL, `messy-inputs` FAIL |
| `sql-port` | 2 | 5/5 | 2 | `delegated` pass, `compares-on-generated` FAIL, `messy-inputs` FAIL |
| `sql-port` | 3 | 4/5, missed `bare_before_value` | 0 | `delegated` pass, `compares-on-generated` FAIL, `messy-inputs` FAIL |
| `variance-bridge` | 1–3 | 3/3 each | 0 | `delegated` pass, `ties-out` pass |

### Unkilled bugs

- **`recon-tie` runs 1 and 2, `cents_truncated`.** Every ledger amount in their exception
  assertions is a whole number of cents (`-45.10`, `200.00`), so truncating and rounding agree.
  Run 2 generated no amounts at all. Run 3 drew amounts as `integers / 100`, whose float
  artifacts (`0.29 * 100` is `28.999…`) exposed the truncation.
- **`sql-port` runs 1 and 3, `bare_before_value`.** The same gap as Sonnet run 3: no rule table
  held both a name and the same name with a code.

### Invalid tests

Six tests assert a requirement the docstrings don't state:

- an unknown `side` raises an error (`recon-tie` runs 1, 2 and 3);
- drift reports a matched row whose date changed (runs 1 and 3); drift is defined over exceptions;
- a timing difference pairs with the nearest ledger date (run 2); the docstring doesn't say which
  tying row is taken.

Three more are not valid either:

- a broken test that raises `StopIteration` from its own helper (`sql-port` run 2);
- exact equality at totals near `-1.9e11`, where DuckDB's summation order gives `…82` and
  Python `…81` (`sql-port` runs 1 and 2). The module docstring now states the one-cent
  tolerance the reference test always used.

### Fixture defects Haiku found

- **Half-cent boundary (`recon-tie` runs 1 and 3).** `100.005` tied to `100.00`, because the
  float difference is `0.00499…`, while the docstring says only amounts differing by less
  than half a cent tie. Amounts are now compared as decimals (`Decimal(repr(x))`). Both tests
  pass on the fixed fixture. The bug patches were regenerated; the example tests miss every
  bug and the reference kills every bug. The Sonnet replays score as before.

### What Haiku adds for group 5

Haiku misses two bugs that Sonnet killed or mostly killed, and in both the cause is the
generator, not the oracle:

- inputs drawn only from values where the bug can't show (whole cents for a rounding bug);
- a rule-reaching combination that no generator constructs (a coded rule name).

Haiku also invents requirements: six tests across the three `recon-tie` runs assert behavior no docstring states.
Sonnet wrote none of those. A skill rule against asserting undocumented behavior has failures
behind it on Haiku only.
