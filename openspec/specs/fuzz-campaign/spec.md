# fuzz-campaign Specification

## Purpose

How assure runs a repository's fuzz and property targets with fresh inputs for a fixed time, which
targets it picks, and how it saves and reports the inputs that make one fail.

## Requirements

### Requirement: Campaign scope

`assure fuzz` SHALL accept the scope arguments `assure audit` accepts. With no scope argument, the
scope SHALL be the lines added or changed since a base ref: `HEAD` by default, the ref given to
`--changed-from`, or the merge base of `HEAD` and the ref given to `--merge-base-with`. Untracked,
non-ignored files count as changed.

#### Scenario: Named file
- **WHEN** the user runs `assure fuzz internal/decode/remote.go`
- **THEN** the campaign's scope is every line of that file

#### Scenario: Uncommitted changes by default
- **WHEN** the user runs `assure fuzz` with uncommitted changes to lines 10-20 of one source file
- **THEN** the scope is lines 10-20 of that file

#### Scenario: Unpushed commits
- **WHEN** the user runs `assure fuzz --merge-base-with origin/main` on a branch with two commits and a clean work tree
- **THEN** the scope is the lines those two commits added or changed

#### Scenario: Nothing changed
- **WHEN** the user runs `assure fuzz` with no scope argument and nothing has changed
- **THEN** assure prints that there is nothing to fuzz, runs no target, and exits 0

#### Scenario: Scope argument with a base ref
- **WHEN** the user passes both a scope argument and `--changed-from` or `--merge-base-with`
- **THEN** assure prints a usage error, runs no target, and exits 2

### Requirement: Time budget

A campaign SHALL stop generating inputs once `--budget` has elapsed, counted from the start of the
campaign and including target discovery. The default SHALL be 5 minutes. After the budget, assure
SHALL allow at most 60 seconds per language to shrink, replay, and record failures already found.

#### Scenario: Default budget
- **WHEN** the user runs `assure fuzz internal/decode` and no target fails
- **THEN** the command finishes generating inputs 5 minutes after it started

#### Scenario: Invalid budget
- **WHEN** `--budget` is zero, negative, or not a duration
- **THEN** assure prints a usage error, runs no target, and exits 2

#### Scenario: Budget spent on discovery
- **WHEN** target discovery uses the whole budget
- **THEN** every target found is reported as not run, with that reason, and none is reported as having passed

### Requirement: Budget split

assure SHALL split the budget evenly between the languages in scope, and each language's remaining
time after discovery evenly between its targets. Time a target leaves unused SHALL go to the
targets that have not started.

#### Scenario: Two languages
- **WHEN** the scope holds Go and Python files and the budget is 4 minutes
- **THEN** each language gets 2 minutes

#### Scenario: Target fails early
- **WHEN** the first of three targets fails after one second of its share
- **THEN** the rest of its share is divided between the other two

#### Scenario: More targets than the budget can hold
- **WHEN** an even split would give each target less than 5 seconds
- **THEN** assure runs as many targets as fit at 5 seconds each and reports every other target as not run
- **AND** a target that is in the directory of a scoped file, or paired with one by the fuzz filename convention, is chosen before any other, and at random among its equals

### Requirement: Fresh inputs

A campaign SHALL generate inputs from a new random seed on every run, unrelated to the `HEAD`
commit, and SHALL record that seed in its findings.

#### Scenario: Two campaigns on one commit
- **WHEN** the user runs the same campaign twice on one commit
- **THEN** the two findings files record different seeds

### Requirement: Target discovery by coverage

A campaign SHALL run every fuzz, property, and sensitivity target that executes at least one line in
the scope when run with its fixed seed, or at its base points for a sensitivity target, wherever the
target's file is.

#### Scenario: System-level property
- **WHEN** a property in `tests/test_pipeline.py` runs a pipeline that calls a function in `src/stages/rounding.py`, and the scope is that function
- **THEN** the campaign runs the property, although no filename pairs it with `rounding.py`

#### Scenario: Sensitivity target in another directory
- **WHEN** a sensitivity target in `checks/pipeline_sensitivity.py` executes a line of `src/stages/rounding.py` at a base point, and the scope is that file
- **THEN** the campaign runs the sensitivity target

#### Scenario: Target that does not reach the scope
- **WHEN** a fuzz target sits beside a file in scope and executes none of its scoped lines
- **THEN** the campaign does not run it

#### Scenario: No target reaches the scope
- **WHEN** no fuzz, property, or sensitivity target executes a line in the scope
- **THEN** assure reports that no target covers the scope, and exits 0

#### Scenario: Ordinary tests
- **WHEN** an example-based test executes a line in the scope
- **THEN** the campaign does not run it

### Requirement: Discovery without coverage

When a language's coverage tool is not installed, a campaign SHALL pair targets with source files by
that language's fuzz filename convention, and SHALL mark each such target as found by name.

#### Scenario: Coverage tool missing
- **WHEN** a Python project has Hypothesis but no coverage tool, and the scope is `src/codec.py`
- **THEN** the campaign runs the properties in `test_codec_fuzz.py`, and the findings mark them as found by name

### Requirement: Coverage reuse

assure SHALL reuse the coverage gathered for target discovery between campaigns on the same commit
with the same adapter while the work tree is clean. It SHALL NOT store or reuse that coverage when
the work tree has uncommitted changes.

#### Scenario: Second campaign on a clean commit
- **WHEN** a campaign runs twice on one commit with a clean work tree
- **THEN** the second runs no target to gather coverage

#### Scenario: Uncommitted change
- **WHEN** a campaign ran on a commit and the user then edits a source file
- **THEN** the next campaign gathers coverage again

### Requirement: Target already failing

A target that fails with its fixed seed during discovery SHALL be reported as a `tests-failing`
finding, and the campaign SHALL NOT spend budget on it.

#### Scenario: Red property
- **WHEN** a property in scope fails with its fixed seed
- **THEN** the findings hold a `tests-failing` finding naming it and no `crasher` for it

### Requirement: Work accounting

The findings SHALL list every target discovered, with whether it ran, the time it ran for, and the
number of completed runs. They SHALL include the number of inputs tried when the test tool reports
it. A target that completed no run SHALL be reported as not run.

#### Scenario: Expensive property
- **WHEN** a property's single run takes longer than its share of the budget
- **THEN** it is reported as not run, with that reason

#### Scenario: Tool that reports no input count
- **WHEN** a fast-check property passes every run in its share
- **THEN** its entry has the number of completed runs and no input count

### Requirement: Crasher findings

A campaign SHALL report the first failure of each target as a finding of kind `crasher`. It SHALL
hold the target, the target's file, the counterexample, and a command that reproduces the failure.

#### Scenario: Go fuzz target fails
- **WHEN** a campaign finds an input that makes `FuzzDecode` fail
- **THEN** the findings hold one `crasher` naming `FuzzDecode`, its test file, the minimized input, and the command

#### Scenario: Reproduction command
- **WHEN** the user runs a crasher's command from the manifest root on the same code
- **THEN** the target fails on the reported counterexample

### Requirement: Replay before reporting

assure SHALL replay each failure once before reporting it. A failure that does not recur SHALL
still be reported, marked as not reproduced.

#### Scenario: Flaky failure
- **WHEN** a target fails during a campaign and passes when its failing input is replayed
- **THEN** the finding is reported and its detail says the failure did not recur on replay

### Requirement: Saved crashers

A campaign SHALL save each failing input or seed in the state directory, and SHALL NOT delete one
that an earlier campaign saved.

#### Scenario: Later campaign finds nothing
- **WHEN** one campaign saves a crasher and the next finds no failure
- **THEN** the first campaign's saved input is still in the state directory

### Requirement: Work tree unchanged

A campaign SHALL NOT create, change, or delete any file in the work tree outside the state
directory, whether it finishes, fails, or is interrupted.

#### Scenario: Crasher found
- **WHEN** a campaign in a clean clone with a user-level manifest finds a Go fuzz crasher
- **THEN** `git status --porcelain --ignored` prints the same output as before the campaign

#### Scenario: Interrupted
- **WHEN** the user interrupts a campaign while a target is running
- **THEN** the work tree is as it was before the campaign, and no test process keeps running

### Requirement: Advisory results

A campaign's results SHALL NOT change the outcome of `assure evaluate`, `assure check`, or the Stop
hook, and SHALL NOT replace the findings of `assure audit`.

#### Scenario: Evaluate after a crasher
- **WHEN** a campaign reports a crasher and `assure evaluate` then runs on the same commit
- **THEN** its report is the same as if the campaign had not run

#### Scenario: Audit findings kept
- **WHEN** `assure audit` wrote findings and a campaign then runs
- **THEN** the audit's findings file is unchanged

### Requirement: Exit status and summary

`assure fuzz` SHALL print one line per target and a last line counting the findings and naming the
findings file. It SHALL exit 0 when every language in scope was fuzzed, whether or not a crasher was
found, 1 when a language could not be fuzzed, and 2 on a usage or manifest error.

#### Scenario: Crasher found
- **WHEN** a campaign finds one crasher and every language ran
- **THEN** the last line reports one finding and the file's path, and the exit status is 0

#### Scenario: Adapter without campaign support
- **WHEN** the scope holds files of a language whose adapter does not support campaigns
- **THEN** assure fuzzes the other languages, names that language and the reason, and exits 1
