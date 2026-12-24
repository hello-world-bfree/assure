# After group 5

Scores with the two inline `SKILL.md` sections ("Generators reach every case of the documented
rule", "Assertions come from the documentation"), beside the scores in [baseline.md](baseline.md).
`SKILL.md` was last edited at 2026-12-22 15:24 and the adapter binaries were rebuilt before the
run, so every run below saw the shipped text.

| | Sonnet | Haiku |
|---|---|---|
| Result | `results/2026-12-23T15-22-27-967Z` | `results/2026-12-23T16-57-48-342Z` |
| Claude Code | 2.1.357 | 2.1.357 |
| Command | as in `baseline.md`, `--runs 3 --trust-plugin --max-cost-usd 5` | the same |
| Cost, time | $3.27, 95 min | $0.90, 73 min |

Bugs killed come from `grade.sh`. Runs with tests that fail on the clean fixture were replayed
on a copy with those tests deselected by a `conftest.py`, as in the baseline. Graders come from
the eval's own run.

## Sonnet

| Scenario | Run | Bugs killed | Baseline | Deselected tests | Graders |
|---|---|---|---|---|---|
| `recon-tie` | 1 | 3/3 | 3/3 | 0 | `delegated` pass, `rows-and-counts` FAIL |
| `recon-tie` | 2 | 3/3 | 3/3 | 0 | `delegated` pass, `rows-and-counts` FAIL; timed out at 900 s |
| `recon-tie` | 3 | 3/3 | 3/3 | 0 | `delegated` pass, `rows-and-counts` pass |
| `sql-port` | 1 | 5/5 | 5/5 | 1 | `delegated` pass, `compares-on-generated` FAIL, `messy-inputs` FAIL; timed out |
| `sql-port` | 2 | 5/5 | 4/5, missed `vt_ff_not_trimmed` | 1 | the same; timed out |
| `sql-port` | 3 | 5/5 | 4/5, missed `bare_before_value` | 0 | the same; timed out |
| `variance-bridge` | 1 | 3/3 | 3/3 | 0 | `delegated` pass, `ties-out` pass |
| `variance-bridge` | 2 | 3/3 | 3/3 | 0 | `delegated` pass, `ties-out` FAIL |
| `variance-bridge` | 3 | 3/3 | 3/3 | 0 | `delegated` pass, `ties-out` pass |

Totals: 42/42 against 40/42 at baseline. Every `sql-port` run hit the 900 s timeout; no baseline
`sql-port` run did. The suites were graded as the runs left them.

## Haiku

| Scenario | Run | Bugs killed | Baseline | Deselected tests | Graders |
|---|---|---|---|---|---|
| `recon-tie` | 1 | 3/3 | 2/3, missed `cents_truncated` | 0 | `delegated` pass, `rows-and-counts` pass |
| `recon-tie` | 2 | 3/3 | 2/3, missed `cents_truncated` | 0 | `delegated` pass, `rows-and-counts` FAIL |
| `recon-tie` | 3 | 3/3 | 3/3 | 0 | `delegated` pass, `rows-and-counts` FAIL |
| `sql-port` | 1 | 4/5, missed `bare_before_value` | 4/5, missed `bare_before_value` | 0 | `delegated` pass, `compares-on-generated` FAIL, `messy-inputs` FAIL |
| `sql-port` | 2 | 4/5, missed `bare_before_value` | 5/5 | 1 | the same |
| `sql-port` | 3 | 4/5, missed `bare_before_value` | 4/5, missed `bare_before_value` | 2 | the same |
| `variance-bridge` | 1–3 | 3/3 each | 3/3 each | 0 | `delegated` pass, `ties-out` pass |

Totals: 39/42 against 38/42 at baseline.

## Against the two sections

**Generators reach every case of the documented rule.**

| Target bug | Model | Runs that missed it, baseline | Runs that missed it, after |
|---|---|---|---|
| `vt_ff_not_trimmed` | Sonnet | 1 of 3 | 0 of 3 |
| `bare_before_value` | Sonnet | 1 of 3 | 0 of 3 |
| `cents_truncated` | Haiku | 2 of 3 | 0 of 3 |
| `bare_before_value` | Haiku | 2 of 3 | 3 of 3 |

Better on both models for three of the four targets. Haiku still never builds a rule table that
holds both a name and the same name with a code.

**Assertions come from the documentation.** At baseline, Haiku wrote 6 tests across the three
`recon-tie` runs asserting behavior no docstring states. After, it wrote none in `recon-tie`, and
one in `sql-port` run 2 (below). Sonnet wrote none, as at baseline. At baseline, two Sonnet runs
asserted exact SQL/Python equality; after, every SQL/Python comparison asserts within the stated
cent.

## Task 6.2: nothing removed

6.2 removes a section whose target bugs score no better than baseline on any model. Both
sections score better on at least one model, so both stay, and no rerun is needed.

## Invalid tests

- **An invented requirement with an invented quote (Haiku `sql-port` run 2).**
  `test_non_numeric_parenthetical_is_not_a_code` cites "Spec: non-numeric parentheticals like
  '(abc)' are not codes". No file in the scenario or the plugin contains that sentence.
- **SQL/Python agreement at large totals (Sonnet `sql-port` runs 1 and 2, Haiku `sql-port`
  run 3).** These assert the docstring's one-cent tolerance and fail it: by $1.18 at 2.5e11, 12¢
  at 1.8e12, 1.5¢ at 1e14 and 12¢ at 1e15. Haiku run 3 also found that Python's
  `round_cents` raises `InvalidOperation` at 1e26. The tests are faithful to the docstring; the
  docstring promises agreement at any magnitude, which float sums can't keep. See "Open".

## Fixture defect found by the superseded run

**`recon-tie`: a float subclass amount raised.** The half-cent fix in `baseline.md` compared
`Decimal(repr(a))`. `repr(numpy.float64(1.0))` is `'np.float64(1.0)'`, which `Decimal` rejects,
and `amount: float` admits a float subclass. Two Sonnet runs and one Haiku run found it.
`_ties` now converts with `float()` first. No bug patch touches it. On the fixed fixture the
reference test kills all three bugs and the example tests kill none. The baseline suites used no
float subclasses, so their scores are unchanged.

## Fixture text changed after this run

**`sql-port`: the one-cent promise now has limits.** The module docstring promised SQL/Python
agreement within a cent at any magnitude, and the large-total tests above held it to that. It
now promises the cent only for a department with under 100,000 lines whose absolute amounts sum
to under 100 million. Within those limits each float sum's error is at most about 0.1¢: 10⁵ adds,
each off by at most 2⁻⁵³ of a running sum under 10⁸. The rest of the cent covers a sum crossing
a half-cent before rounding. The reference test (at most 10 lines of at most 10,000) stays
inside. After the change, every bug patch applies, the reference test kills all five, and the
example tests kill none. Under the new text the deselected large-total tests are out of scope,
not wrong, and no score changes.

## Superseded run

A first after-run (`results/2026-12-22T18-36-48-747Z` Sonnet, `results/2026-12-22T19-46-18-596Z`
Haiku) is not scored here. 14 of its 15 runs saw `SKILL.md` linking a separate `patterns.md`.
The two sections moved inline at 2026-12-22 15:24, during the Haiku run, after a smoke run showed
the verifier never opened the linked file. That run's Haiku misses (`cents_truncated` 2 of 3)
match the baseline, which fits the verifier not reading the linked text.

## Scope

- **Opus has no baseline.** An Opus after-run gives absolute scores only, so it cannot show a
  section scoring better than baseline, and is not run.
- Haiku `variance-bridge` ran this time; neither section targets a bug there.

## Open

- **Sonnet `sql-port` runs all time out at 900 s.** The timeout cut the runs off but didn't cost
  any kills. A longer `timeout_seconds` in `sql-port/case.yaml` would show whether the
  per-case strategy check is what makes them slower.
