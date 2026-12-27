# Design

## Context

See proposal.md § Why. The requirements are in `specs/`.

A campaign already runs each adapter in a temporary copy of the work tree, finds targets by the lines
they execute, splits the budget with a scheduler in `internal/adapterkit`, and writes
`<state dir>/fuzz/findings.json`. The decisions behind that are in
`openspec/changes/archive/2026-12-26-fuzz-campaign/design.md`; this design adds a third type of target
to it.

## Goals / Non-Goals

**Goals**
- A declaration needs no assure package installed in the repository.
- Ranking and the expected list live in the core. Adapters only measure.

**Non-Goals**
- Stepping two inputs at once, or searching for the exact location of a jump.
- Proposing targets, base points, or steps. assure has no domain knowledge.
- Configuring how many changes are reported. A setting can come once 3 has proved wrong.

## Decisions

### 1. Declarations are files with a fixed shape

| Language | File | Shape |
|---|---|---|
| Python | `*_sensitivity.py` | module-level `POINTS` (name → inputs), `STEPS` (input → step), and `run(point)` returning a dict of outputs |
| TypeScript | `*.sensitivity.ts`, `.tsx`, or `.mts` | exports `points`, `steps`, and `run(point)`, which may be async |
| Go | `*_sensitivity_test.go` | `func Sensitivity<Name>() (points map[string]map[string]float64, steps map[string]float64, run func(map[string]float64) (map[string]float64, error))` |

A Python or TypeScript file is one target, named after the file. Each Go function is one target. Go's
file ends in `_test.go` so that it stays out of production builds. Its inputs are all numeric; a target
that needs a fixed string closes over it.

The Python and TypeScript patterns join `patterns.test`, which gives the files the role `test`. The
adapters leave them out when they pick test files to run, or `VER-FAIL-ON-BASE` would expect one to
fail on the base commit.

A `.sensitivity.cts` file has the same role but usually fails to load, because vitest does not strip its types. It
is still recognized, so that it gives an error rather than being ignored. A TypeScript unit also runs the
declarations of packages nested in it, as vitest does for tests; one that cannot load there is `not-run`.

*Alternative rejected:* a manifest block naming an entry point. The repository still needs code that
calls the calculation with one input replaced, so the declaration would be split across two files.

*Alternative rejected:* a decorator or helper from an assure package. It would add a runtime dependency
in three ecosystems.

### 2. The adapter runs a driver in the copy

The adapter writes a driver into the copy. The driver loads one declaration, runs the points and steps
in declared order, and writes one JSON line per run to a file in the adapter's temporary directory. A scan
killed at the end of its share therefore keeps every completed run. Writing to a file keeps the target's own
prints out of the results.

- **Python:** a script run with the unit's interpreter. It adds and subtracts with the point's own type.
- **Go:** a generated `_test.go` file in the declaration's package, with the same package clause. The binary
  is the instrumented one that discovery builds.
- **TypeScript:** a generated test file run by the unit's vitest, so the project's transforms and aliases
  apply. Vitest runs only files its `include` matches, and has no flag for that, so the campaign reporter sets
  `include` to the driver in `onInit`: in the first project whose root holds the declaration, and to nothing in
  the others, so the driver runs once. A run on vitest 4.1.12 confirmed this for a plain config, an async function
  config, and a config with two projects.

Discovery runs the driver at the base points only. A failure there becomes `tests-failing`, as for any other
target. The first and last run of a base point are compared as text, so any difference counts as not
repeatable. A clock that did not move between the two runs is not noticed; finding it would need a wait.

*Alternative rejected:* for vitest, a wrapper config that imports the project's and replaces `include`. It would have to
resolve function configs and multi-project configs itself.

### 3. Protocol

`describe` gains an optional `"sensitivity": true`, which is valid only beside `"campaign": true`, and
moves to protocol 4. `campaign` moves to protocol 1. Its flags do not change. Its response changes as
follows:

- a target gains an optional `kind`, `sensitivity`, and such a target has `steps_run` and
  `steps_declared` instead of `inputs`;
- a new list, `measurements[]`, has one entry per step: `target`, `path`, `point`, `input`, `step`,
  `direction` (`up` or `down`), and either `outputs` (name → `base` and `value`) or `error`.

Numbers travel as decimal strings, because a Python `Decimal` or a large integer loses digits as a JSON
number. The core shows the strings as received and ranks on their `float64` values. The client rejects a
measurement whose target did not run, a duplicate measurement, and a value that is not a finite number. It also
rejects a target whose step count differs from its measurements. A step must be positive in the schema, so a
declaration with no steps, or a step that is not positive, is `not-run` and never reaches the core.

*Alternative rejected:* the adapter ranks and returns only the top changes. The core could then not replace
an expected change with the next one, and three adapters would each implement the ranking.

### 4. Ranking

The size of a change is `|value − base| / max(|value|, |base|)`. It lies between 0 and 2 and is defined
when the base is 0. Ties keep declared order, so two campaigns on the same code report the same findings.

The top 3 are reported even when nothing is wrong, since a smooth calculation also has a largest change.
The median size beside each one is what tells a reader whether it stands out.

Failed steps are reported on top of the 3, because a crash has no size to rank.

*Alternative rejected:* every change above a ratio set in the manifest. The right ratio depends on the step
and the calculation, so each repository would have to tune it.

*Alternative rejected:* dividing by the base output alone. It is undefined at 0, a common base value for
fees and adjustments.

### 5. Findings

The `audit-findings` schema gains the kind `sensitivity`, which requires `path`, `target`, and a
`sensitivity` object holding the fields under "Finding content". `detail` states the same in one sentence.
There is no `line`, `level`, or `reproduce`. The addition is optional, so the version stays 0.

The finding ID hashes the file, target, point, input, direction, and output, but not the values. The same
jump keeps its ID when its size changes.

### 6. Expected changes

`expected-sensitivity.yaml` is validated by its own schema and loaded beside `LoadResolutions`. It is
human-only in the same way as `coverage-resolutions.yaml`: the skills tell agents to propose an entry and
leave the edit to the human. No hook enforces that, since `drop-policing` removed the guard.

```yaml
- path: src/fees_sensitivity.py
  target: fees_sensitivity.py
  point: at_cap
  input: amount
  direction: up
  output: fee
  max_change: 0.2
  rationale: The fee is capped at 500, so it stops growing here.
  approver: brandon
```

An entry for a failure has `fails: true` in place of `output` and `max_change`.

`max_change` keeps an entry from hiding a new bug at the same place. The file is loaded before any target
runs, so a mistake in it costs no budget. `assure evaluate` does not read it: a broken file must not affect a
verdict.

*Alternative rejected:* an expected list inside the declaration. Agents are
allowed to edit test files, so one could silence its own findings without breaking a rule.

### 7. Budget

Selected sensitivity targets run first. A scan has a fixed number of steps and usually finishes within
seconds, so the time it leaves goes to the fuzz targets, which can use any amount. When the budget holds fewer
than all targets, sensitivity targets are chosen by the existing rule, near ones first, with no preference
over fuzz targets.

## Risks / Trade-offs

- [Every campaign reports up to 3 findings per output, even for smooth code] → the median beside each, the
  expected list, and the advisory status. If this proves noisy, a floor on size relative to the median is the
  next thing to try.
- [Steps of different relative sizes are ranked together, so an input with a coarse step crowds out others]
  → `reference.md` tells the user to pick steps of similar effect.
- [A jump between two steps is missed] → base points must sit near boundaries; `reference.md` says so.
- [A slow target with many points uses its whole share] → partial results are kept, and the entry shows how
  many steps ran.
- [A declaration may need an alias that only a later vitest project defines] → the import fails at the base point,
  so the target is reported as `tests-failing` with that error.

## Migration Plan

`assure` and all three adapters are released together, as for `fuzz-campaign`. That change is not released
yet; if both go out in one release, users see a single protocol change. Rolling back means installing the
previous release, which ignores `expected-sensitivity.yaml`.
