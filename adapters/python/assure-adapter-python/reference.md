# Python testing reference

How `assure-adapter-python` turns pytest tests into evidence. Read this with the `assure-testing`
skill; this file covers only what is specific to Python.

- [Setup](#setup)
- [Running tests](#running-tests)
- [The seed](#the-seed)
- [Properties with Hypothesis](#properties-with-hypothesis)
- [Generators and assertions](#generators-and-assertions)
- [Fuzz files (`VER-ROBUST-FUZZ`)](#fuzz-files-ver-robust-fuzz)
- [Campaigns (`assure fuzz`)](#campaigns-assure-fuzz)
- [Sensitivity targets (`assure fuzz`)](#sensitivity-targets-assure-fuzz)
- [Mutation (`VER-MUTATION-CHANGED`)](#mutation-ver-mutation-changed)
- [Fail-on-base (`VER-FAIL-ON-BASE`)](#fail-on-base-ver-fail-on-base)

## Setup

A unit is the directory holding the nearest `pyproject.toml`. The adapter needs a `uv.lock` at or
above it and a synced virtualenv (`.venv`, or `UV_PROJECT_ENVIRONMENT`). It never runs `uv` itself;
a missing or out-of-range tool fails with `environment` and the fix `uv sync --locked`.

Add the tools to the `dev` group:

```sh
uv add --dev pytest pytest-randomly pytest-cov hypothesis cosmic-ray
uv sync --locked
```

`pytest-cov` brings `coverage` and `cosmic-ray` brings `parso`. A version outside the adapter's
supported range fails with `environment` naming the range; `assure-adapter-python tools --root .`
lists what resolved.

When the manifest's directory has no `pyproject.toml` in it or above it, `assure tools` lists every unit
below it, and each install line runs in the directory of that unit's lockfile. A unit with no `uv.lock`
is left out when another has one, and so is a unit inside a listed one.

Add `.hypothesis/` to `.gitignore`; Hypothesis writes its example database there.

`poetry.lock`, `pdm.lock`, or `Pipfile.lock` beside `uv.lock` is refused, and `requirements*.txt` is
ignored. Setting `python_files`, `python_classes`, or `python_functions` in the pytest configuration
is refused for fail-on-base and mutation, which rely on pytest's default test names: files
`test_*.py` or `*_test.py`, functions `test*`, classes `Test*`.

## Running tests

`VER-TESTS-PASS` runs every test in each unit holding a changed file, shuffled by pytest-randomly
with the adapter's seed:

```sh
uv run pytest -p randomly -p hypothesispytest --randomly-seed=<seed> --hypothesis-seed=<seed> --hypothesis-profile=default
```

A test that passes only in one order fails here. A test file that fails to collect (an import or
syntax error) counts as an erroring test, not as no tests.

## The seed

The adapter derives one seed from the `HEAD` commit, sets it as `ASSURE_SEED`, and passes it to both
pytest-randomly and Hypothesis, so reruns on one commit order tests and generate inputs
identically. It also loads Hypothesis's `default` profile, because under `CI` Hypothesis would load
its `ci` profile, which sets `derandomize` and ignores the seed. Leave tests unseeded: no
`conftest.py`, settings profile, `@seed`, or `derandomize`.

## Properties with Hypothesis

```python
from hypothesis import given, strategies as st

from codec import decode, encode


@given(st.binary())
def test_decode_inverts_encode(data):
    assert decode(encode(data)) == data
```

A failing property prints its shrunk counterexample. Keep it as an `@example` (see Fuzz files).

## Generators and assertions

The Hypothesis and pytest calls for the skill's generator and assertion rules.

**Every member of a named set.** Sample from the set the rule names. A filter such as
`characters(exclude_categories=[...])` drops whole Unicode categories, so check it against the set.

```python
SEPARATORS = "-_./"  # the set the docstring names
part = st.text(alphabet="ABC123", min_size=1, max_size=4)
sku = st.builds(
    lambda sep, parts: sep.join(parts),
    st.sampled_from(SEPARATORS),
    st.lists(part, min_size=2, max_size=4),
)
```

**Values where the operation changes the result.** Whole seconds round and truncate alike;
milliseconds divided by 1000 don't.

```python
seconds = st.integers(0, 10**7).map(lambda ms: ms / 1000)
duration = st.one_of(st.just(0.0), st.just(0.5), seconds)
```

`one_of` shrinks toward its earlier arguments, so put the fixed edges first.

**Inputs where two rules both match, and repeated keys.** Use `@st.composite` to build one value
from another, so the overlap is there on every draw.

```python
@st.composite
def overlapping_routes(draw):
    path = draw(st.sampled_from(["/users/me", "/users/new"]))
    routes = draw(st.permutations([path, "/users/{id}", "/health"]))
    return routes, path


@st.composite
def repeated(draw, item):
    base = draw(st.lists(item, min_size=1, max_size=3))
    return draw(st.lists(st.sampled_from(base), max_size=60))
```

**A documented tolerance.** Pass it as `abs`; with `abs` alone, `approx` ignores its relative
tolerance. For data frames, `assert_frame_equal` checks `|a - b| <= atol + rtol * |b|` with
`rtol=1e-5` by default, so set `rtol=0` to get exactly the documented bound.

```python
import pytest
from pandas.testing import assert_frame_equal

assert got == pytest.approx(want, abs=0.001)
assert_frame_equal(got_df, want_df, check_exact=False, rtol=0, atol=0.001)
```

## Fuzz files (`VER-ROBUST-FUZZ`)

A parser, decoder, or any function over untrusted input gets a fuzz file. For
`<unit>/<dir>/<stem>.py` the adapter looks in two places:

- `<unit>/<dir>/test_<stem>_fuzz.py`, beside the source
- `<unit>/tests/<dir>/test_<stem>_fuzz.py`, with a leading `src/` dropped from `<dir>`:
  `src/pkg/decode.py` → `tests/pkg/test_decode_fuzz.py`

```python
from hypothesis import example, given, strategies as st

from pkg.decode import decode


@given(st.text())
@example('{"a":')
@example("\x00")
def test_decode_never_raises_unexpectedly(text):
    try:
        decode(text)
    except ValueError:
        pass
```

- Every crasher you fix becomes an `@example`. Examples run before generated inputs, on every run,
  so the decorator is the regression test.
- The name starts with `test_`, so `VER-TESTS-PASS` runs the file too.
- A changed source file with no fuzz file reports zero fuzz cases.

## Campaigns (`assure fuzz`)

A campaign runs, with new random inputs, every Hypothesis property that executes a line in the scope:
`@given` functions and methods, and the `TestCase` of a `RuleBasedStateMachine`. A property may be in
any test file of the unit that pytest collects with the project's own options. Lines run in another
process, or while a module is imported, do not count.

Without `pytest-cov` and `coverage`, a campaign runs only the properties in the scoped files' fuzz
files (see above).

Properties run in a copy of the unit's tracked and untracked files. A test that needs an ignored file
or the `.git` directory fails there and is reported as already failing.

- **Rounds.** Each round is a new pytest process with a new seed and more examples than the last, up to
  50,000. A property's own `@settings(max_examples=...)` wins, so it gets more rounds instead.
- **Time limits.** Hypothesis's `deadline` and health checks are off unless the property sets them, and
  `pytest-timeout` is off.
- **Replay.** The example database is saved with the finding. It is empty for a property that sets
  `database=None`, so the reproduce command may then pass.

To turn a crasher into a regression test, add the counterexample's values to the property as an
`@example`. For a state machine, write a test that makes the calls the counterexample lists.

## Sensitivity targets (`assure fuzz`)

A sensitivity target finds the inputs where a small step changes a result far more than other steps do,
such as a cap, a rounding boundary, or an off-by-one in a date window. It is a file named
`*_sensitivity.py`:

```python
from decimal import Decimal

from fees import fee

POINTS = {
    "below_cap": {"amount": Decimal("24999"), "rate": Decimal("0.02"), "currency": "USD"},
    "small": {"amount": Decimal("100"), "rate": Decimal("0.02"), "currency": "USD"},
}

STEPS = {"amount": Decimal("1"), "rate": Decimal("0.0001")}


def run(point):
    return {"fee": fee(point["amount"], point["rate"], point["currency"])}
```

- `POINTS` names the base points. A campaign runs each one, then moves one input at a time up and down by
  its step, then runs the base point again.
- `STEPS` gives a positive `int`, `float`, or `Decimal` for each input to move. Python adds the step to the
  input, so a `Decimal` input needs a `Decimal` or `int` step. An input without a step keeps its base value
  and can have any type.
- `run` returns a dict of named numbers. An exception at a step is reported; at a base point, it stops the
  target. A target whose base point gives other outputs the second time is not reported on, so `run` must
  not read the clock or a random source. A clock that did not move between the two runs, such as a time in
  whole seconds, is not noticed.
- Each run gets its own deep copy of the point.

Choose the points and steps so that a jump shows:

- Put a base point within one step of each boundary the code has. A jump between two steps is not seen.
- Pick steps that change the outputs by similar amounts. All steps of an output are ranked together, so
  one coarse step hides the others.
- Include a point far from any boundary. The median change is what a jump is compared with.

The 3 largest changes to each output are reported even when the code is right, so compare a change's
`change` with its `median_change`. A human records a jump that is meant to be there in
`expected-sensitivity.yaml`.

The file is imported as pytest imports a test file, but without pytest: `conftest.py`, fixtures, and the
`pythonpath` option do not apply. The unit and its `src/` are on the path. Lines run while the file is
imported do not count as reaching the scope. Without `pytest-cov` and `coverage`, a campaign runs only the
declarations named after a scoped file: for `fees.py`, `fees_sensitivity.py` in the places that hold its
[fuzz file](#fuzz-files-ver-robust-fuzz).

Every `*_sensitivity.py` has the role `test`, so it is not mutated and needs no coverage. Rename a module
of your application that has such a name. A `test_*_sensitivity.py` is an ordinary test file, not a
declaration.

## Mutation (`VER-MUTATION-CHANGED`)

cosmic-ray mutates only mutants lying wholly within lines changed since `--changed-from`, in tracked
source files, on a copy of the unit. `git add` a new file to have it mutated locally.

- **Tests per file.** A coverage run records which tests execute each changed line, and only those
  tests judge that file's mutants. A changed line executed outside any test (at import time, such as
  a `def` line or a module constant) widens the file to the whole suite. A file no test reaches
  reports every mutant `NoCoverage` without running it.
- **Baseline.** The selected tests must pass before mutation, or the run fails.
- **Outcomes.** Failing tests or a collection error → `Killed`; all passing → `Survived`; over
  `max(60 s, 20 × baseline)` → `Timeout`. Any other pytest exit fails the run.
- **Score.** `(Killed + Timeout) / (Killed + Timeout + Survived + NoCoverage)`, against the level's
  threshold.
- **Syntax guard.** Every changed file must parse with parso first. Syntax parso does not support
  (PEP 758 `except A, B:`, PEP 701 f-strings nesting the same quote) fails the run with
  `environment`, naming the file and line, and no mutant runs.

The operator set keeps comparison, boolean, unary, number, and loop operators, and drops these:

| Dropped | Why |
|---|---|
| binary replacements across families: arithmetic (`Add Sub Mul Div FloorDiv Mod`), bitwise (`LShift RShift BitOr BitAnd BitXor`), and `Pow` with anything | `+ → <<` kills say little and dominate volume |
| `Lt LtE Gt GtE` ↔ `Is IsNot` | kills are type errors |
| `ExceptionReplacer`, `RemoveDecorator` | kills are import failures |
| `VariableReplacer`, `VariableInserter` | replacements drawn from `random`; reruns differ |

## Fail-on-base (`VER-FAIL-ON-BASE`)

For a change with a commit whose subject is typed `fix` (`fix:` or `fix(<scope>):`), the adapter
selects every test in a changed test file whose source text (decorators included) differs from the
test with the same node id at the base, or that has no such test there. It builds the base tree,
copies in the change's test files, and runs the selected tests against the base code. Each must fail
there. Follow the fail-first loop in `assure-testing`, with these Python rules:

- Any edit to a test's text selects it, including a refactor that still passes on the base. Keep
  unrelated test edits out of a fix commit's range.
- Reproduce the bug through code that existed at the base. A test that imports something the fix
  added fails to collect there, and counts as an error, not as a failure.
- Parameterized cases fold into one result per test: the test fails on base when any case fails.
- Pair every fix with a reproducing test. A fix that selects no test passes with a note, unless the
  manifest sets `require_fix_test: true`.
