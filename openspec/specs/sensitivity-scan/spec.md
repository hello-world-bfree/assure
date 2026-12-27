# sensitivity-scan Specification

## Purpose

How a repository declares calculations whose inputs assure steps up and down, and how assure ranks
and reports the steps that change an output the most, without affecting any verdict.

## Requirements

### Requirement: Target declaration

A repository SHALL declare a sensitivity target in a file named by a per-language convention that
the adapter's reference states. A target SHALL give one or more named base points, a positive step
for each numeric input to perturb, and a function that takes a point and returns named numeric
outputs.

#### Scenario: Python target
- **WHEN** `src/fees_sensitivity.py` declares base points, steps, and a run function, and that function executes a line in the scope
- **THEN** the campaign runs it as a sensitivity target

#### Scenario: Input without a step
- **WHEN** a base point holds a `currency` input and no step names it
- **THEN** every run gets the base point's `currency` unchanged

#### Scenario: Malformed declaration
- **WHEN** a declaration has no base points, no steps, two base points or two steps with one name, a step that is zero or negative, or a step for an input that a base point lacks
- **THEN** the target is reported as not run, with a reason naming the problem

### Requirement: Declarations are not ordinary tests

A sensitivity declaration file SHALL have the role `test`. It SHALL NOT be mutated, need coverage,
or be selected as a test by any objective.

#### Scenario: Declaration added in a fix commit
- **WHEN** a commit typed `fix` adds a sensitivity declaration and a regression test
- **THEN** `VER-FAIL-ON-BASE` judges only the regression test

### Requirement: Perturbation

For each base point, a campaign SHALL run the target at the point, then once with each stepped input
raised by its step and once with it lowered, leaving every other input at its base value.

#### Scenario: Two inputs at one point
- **WHEN** a target has one base point and steps for `rate` and `days`
- **THEN** the campaign runs the point itself and four steps: `rate` up and down, and `days` up and down

#### Scenario: Exact input types
- **WHEN** a Python base point and its step are both `Decimal`
- **THEN** the stepped input is the exact `Decimal` sum or difference

### Requirement: Base point failures

A target whose run at a base point fails, or returns an output that is not a finite number, SHALL be
reported as a `tests-failing` finding and SHALL NOT be perturbed.

#### Scenario: Base point raises
- **WHEN** the run function raises at the base point `month_end`
- **THEN** the findings hold a `tests-failing` finding naming the target and `month_end`, and no `sensitivity` finding for the target

### Requirement: Repeatable outputs

A campaign SHALL run each base point a second time after its steps. When the two runs' outputs
differ, it SHALL report the target as not run, with the reason that its outputs are not repeatable,
and SHALL report no `sensitivity` finding for it.

#### Scenario: Output depends on the clock
- **WHEN** a target's output includes the current time, and the clock moved between the two runs of a base point
- **THEN** the target is reported as not run because its outputs are not repeatable

### Requirement: Change size

The size of a change SHALL be the absolute difference between the stepped and the base output,
divided by the larger of their absolute values. A step that leaves an output unchanged SHALL NOT be
reported.

#### Scenario: Output doubles
- **WHEN** an output is 100 at the base point and 200 after a step
- **THEN** the size of the change is 0.5

#### Scenario: Base output of zero
- **WHEN** an output is 0 at the base point and 7 after a step
- **THEN** the size of the change is 1

### Requirement: Ranking

For each output of each target, assure SHALL rank the changes at all of its base points by size and
report the 3 largest as `sensitivity` findings, after leaving out those recorded as expected.

#### Scenario: More changes than are reported
- **WHEN** ten steps change the output `fee`, and none is recorded as expected
- **THEN** the findings hold the three largest changes to `fee`

#### Scenario: Two outputs
- **WHEN** a target returns `fee` and `balance`, and at least three steps change each
- **THEN** the findings hold three changes to `fee` and three to `balance`

### Requirement: Failed steps

A step whose run fails, omits an output the base point returned, or returns an output that is not a
finite number SHALL be reported as a `sensitivity` finding that holds the failure, in addition to
the ranked changes.

#### Scenario: Division by zero below a boundary
- **WHEN** lowering `days` from 1 to 0 makes the run function raise
- **THEN** the findings hold a finding naming `days`, the base point, the direction, and the error

### Requirement: Finding content

A `sensitivity` finding SHALL name the target, its file, the base point, the input, the step, and
the direction. For a changed output it SHALL also hold the output's name, its values before and
after, the size of the change, and the median size of all changes to that output.

#### Scenario: Reader judges a finding
- **WHEN** a step changes `fee` by a size of 0.4 and the median change to `fee` is 0.001
- **THEN** the finding holds both numbers

### Requirement: Expected changes

assure SHALL read expected changes from `expected-sensitivity.yaml`, in the directory that holds
`coverage-resolutions.yaml`. An entry SHALL name the file, target, base point, input, and direction,
and hold a rationale and an approver. It SHALL give either an output with the largest size expected,
or that the step fails.

#### Scenario: Known cap
- **WHEN** an entry expects raising `amount` at `at_cap` to change `fee` by at most 0.2, and the change is 0.15
- **THEN** the change is not reported, and the next largest change to `fee` takes its place

#### Scenario: Known change grows
- **WHEN** the same entry exists and the change is now 0.6
- **THEN** the change is ranked as if there were no entry

#### Scenario: Known failure
- **WHEN** an entry says that lowering `days` at `first_day` fails, and it does
- **THEN** the failure is not reported

#### Scenario: Invalid file
- **WHEN** `expected-sensitivity.yaml` does not match its schema or holds two entries for one change
- **THEN** `assure fuzz` prints the error with its line, runs no target, and exits 2

### Requirement: Stale expected entries

A campaign SHALL name each expected entry whose target completed its scan without producing the
change or failure the entry describes.

#### Scenario: Base point renamed
- **WHEN** an entry names the base point `month_end` and the declaration now calls it `month_close`
- **THEN** the summary names the entry as matching nothing, and the exit status is unaffected

### Requirement: Scan within the campaign budget

A campaign SHALL run the sensitivity targets it selects before its other targets, each within its
share of the budget. A scan cut off by the end of its share SHALL report the changes measured so
far, with the number of steps run and the number declared.

#### Scenario: Short scan
- **WHEN** a sensitivity target finishes after one second of a 30-second share
- **THEN** the remaining 29 seconds are divided between the targets that have not started

#### Scenario: Scan cut off
- **WHEN** a target declares 400 steps and its share ends after 150
- **THEN** its entry shows 150 of 400 steps, and the findings cover those 150

### Requirement: Pairing without coverage

When a language's coverage tool is not installed, a campaign SHALL pair a sensitivity declaration
with the source file its name is derived from.

#### Scenario: Coverage tool missing
- **WHEN** a Python project has no coverage tool and the scope is `src/fees.py`
- **THEN** the campaign runs `src/fees_sensitivity.py`, marked as found by name

### Requirement: Adapter without sensitivity support

When an adapter supports campaigns but not sensitivity targets, a campaign SHALL still run that
language's fuzz and property targets.

#### Scenario: One adapter lacks support
- **WHEN** the scope holds files of a language whose adapter supports campaigns only
- **THEN** the campaign fuzzes that language, and the exit status is the same as without sensitivity targets
