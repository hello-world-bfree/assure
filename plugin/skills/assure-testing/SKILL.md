---
name: assure-testing
description: >-
  How to write tests in a repo governed by assure (an assurance.yaml at the root).
  Use when writing or changing tests, property tests, fuzz targets, or fuzz corpora; when
  reproducing a bug before fixing it; when assure check or assure evaluate reports a failing
  objective; or when uncovered code needs a coverage resolution.
---

# Testing under assure

`assure` decides pass or fail from evidence the adapters collect. These rules hold in every
language. For the language's tools, flags, and idioms, run `assure classify <path>` to get the
file's language, then `assure reference <lang>`. Read the reference before the first test edit in
a session.

## Properties over examples

A test protects a behavior, stated as something that holds for every input in a space. Write it as
a **property**: generate inputs, assert the invariant. Typical invariants are round trips
(decode after encode is identity), equivalence with a simpler model, idempotence, ordering, and
"never panics, always returns a value or an error".

- Hand-picked examples are for a case a generator cannot reach, and for regression seeds.
- Any function over untrusted bytes or text gets a fuzz target with a committed seed corpus.
- A test earns its place only if it can fail when the behavior changes. `VER-MUTATION-CHANGED`
  measures this: a surviving mutant is a line whose behavior no test observes.
- Prefer one property to a table of examples: it covers more inputs and is one test to maintain.

## Generators reach every case of the documented rule

When a docstring or spec states a rule over the input (a named set, a rounding step, a precedence
order, a tolerance), read it as a list of cases and make the generator draw a value for each.
One example of each input kind covers the kinds, not the rule.

- **Every member of a named set.** Draw from the whole set the rule names. Check any alphabet or
  exclusion argument against it: a filter can silently drop members.
- **Values where the operation changes the result.** If the code rounds a duration to the second,
  whole seconds round and truncate alike. Draw fractional ones, on both sides of a half.
- **Inputs where two rules both match.** Precedence shows only when it decides the result. If a
  router tries literal routes before patterns, generate a table holding both `/users/me` and
  `/users/{id}`, then request `/users/me`. Build the overlap on purpose; independent draws
  rarely produce it.
- **Boundaries and repeats by construction.** Mix fixed edge values (zero, empty, the tolerance
  edge) into the strategy, and draw keys from a small base so they repeat.

Before you finish, name the strategy that draws each case of the rule. Add one for any case that
has none. The language reference's "Generators and assertions" section has the calls.

## Assertions come from the documentation

Assert what the docstring, spec, or requirement states, and nothing more. Each assertion traces to
a sentence you can quote.

- Where the documentation is silent (how invalid input is handled, which of several equal
  candidates wins), leave the behavior unasserted and list it in your report as an open question.
- Where it states a tolerance, assert within that tolerance, not exact equality.

Outside a bug reproduction, a failing test means one of two things. If it contradicts a sentence
you can quote, it found a defect: keep it and report the defect. If you can't quote one, remove
the assertion and report the question.

## Fail-first for bug fixes

A bug fix starts **red**:

1. Write a test that reproduces the bug through the API that existed before the fix.
2. Run it on the unfixed code. It fails, for the reason the report gives. A compile error is not
   red.
3. The implementer fixes the code. The test goes green.
4. The human commits with a subject typed `fix` (`fix:` or `fix(<scope>):`). `VER-FAIL-ON-BASE`
   then reruns the test on the base commit and requires it to fail there.

Every fix gets a reproducing test. A fix that changes no test passes `VER-FAIL-ON-BASE` with only a
note, unless the manifest sets `require_fix_test: true`.

Agents do not commit.

## Coverage resolutions

Uncovered code needs one of four resolutions (`VER-COVERAGE-RESOLUTION`):

| Resolution | Meaning | What to do |
|---|---|---|
| `missing-test` | a requirement exists; no test exercises it | write the test, or report why it cannot be written yet |
| `missing-requirement` | the code does something no requirement asks for | report it; the spec or the code changes |
| `dead` | unreachable | report it for deletion |
| `deactivated` | present but switched off in this build | report it with the switch that disables it |

Resolutions live in `coverage-resolutions.yaml` beside the manifest: in `.assure/` for an
`assurance.yaml` in the repository, or next to a user-level manifest. Agents may not edit it. Report the
function, the resolution, and a rationale; a human records it.

## Expected sensitivity changes

`assure fuzz` leaves out a sensitivity change that `expected-sensitivity.yaml` records as expected. The
file is beside `coverage-resolutions.yaml`. Agents may not edit `expected-sensitivity.yaml`. Report the
entry you propose, with its `max_change` and a rationale that names the rule behind the jump; a human
records it.

## Reading assure output

`assure check --fast` and the Stop hook print one line per objective (`pass`, `fail`,
`advisory-fail`), then details for each failure. `assure evaluate --changed-from <ref>` decides
every applicable objective and writes a report. In both:

- `fail` on a required objective blocks. Fix the cause the details name.
- `advisory-fail` does not block. Mention it in your report.
- A failure that names an adapter missing from `PATH`, or tools not installed, is outside your
  reach. Report it to the human.
- `assure context <path>` lists the objectives that apply to a path at its level.

## Designing for deterministic simulation

Code is testable when every source of nondeterminism enters through a parameter: time, randomness,
I/O, scheduling. A component written that way can run under a simulator that controls all of them
from one seed, so any failure replays exactly.

- Pass clocks, random sources, and I/O as interfaces; production wires the real ones.
- Make the seed of every generated test visible in its failure message.

## Formal models and differential testing

A component that declares `formal:` has a formal model: a small specification proved correct
separately. The implementation is tied to it by **differential testing**: generate inputs, run both
the model and the implementation, and require identical results. The model's theorem statements
(`challenge`) belong to humans; leave them unchanged. `FM-LINK` counts the mismatches and the inputs
tried.
