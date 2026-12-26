# Design

## Context

See proposal.md § Why. The requirements are in `specs/fuzz-campaign/spec.md`.

`assure audit` already has the shape a campaign needs: `ResolveScope` turns arguments into files and
line ranges, `writeAuditScope` hands them to an adapter, and `AuditFindings` is validated and
written to `<state dir>/audit/findings.json`. `app.Audit` deletes `<state dir>/audit` on each run.

Adapters run `VER-ROBUST-FUZZ` on targets paired with a source file by package (Go) or filename
(Python, TypeScript), in the work tree, with a seed from `HEAD`. The Python and TypeScript adapters
also build copies of a unit outside the work tree, for mutation (`workTree` in
`assure-adapter-python/shadow.go`) and fail-on-base (`baseTree` in both).

Tool behavior that shapes the design:

| Tool | Fact | Checked against |
|---|---|---|
| `go test -fuzz` | writes a crasher to `testdata/fuzz/<Target>/<hash>` under the package directory and prints `execs: N` | a run on Go 1.27.5 |
| `go test -fuzz` | accepts one target in one package per invocation | `go help testflag` |
| rapid 1.3.0 | every flag has a `RAPID_*` environment variable; a failure writes a fail file under the package's `testdata/rapid`, which `-rapid.failfile` replays from any absolute path; a pass logs `OK, passed N tests` | `engine.go`, and a run |
| Hypothesis | its pytest plugin marks every property `hypothesis`; `--hypothesis-show-statistics` prints example counts; `HYPOTHESIS_STORAGE_DIRECTORY` moves the example database; shrinking may take 300 s | installed package source; the first three by a run on 6.178.0 |
| Hypothesis | `--hypothesis-seed` and `hypothesis.seed()` both turn the example database off | `core.py`, and a run on 6.178.0 |
| fast-check 4 | run count and time limit are set only from project code; a failure prints its seed and counterexample; a pass prints no count; a seed outside the signed 32-bit range is truncated, and the truncated value is printed | type declarations, `reference.md`; the seed facts by a run on 4.11.1 |

## Goals / Non-Goals

**Goals**
- Killing a campaign at any point leaves nothing to clean up in the work tree.
- An adapter without `campaign` keeps working for every other command.

**Non-Goals**
- Replacing `ci/fuzz-nightly.sh`, which runs without assure installed.
- Keeping Go's generated corpus between campaigns. Go's own build cache already does.
- Changing how `VER-ROBUST-FUZZ` picks targets. A verdict must not depend on this discovery until it
  has been used for a while.

## Decisions

### 1. A campaign runs in a copy of the work tree

Each adapter copies the unit's tracked and untracked, non-ignored files into a temporary directory
and runs there. The copy holds uncommitted edits, which is the code the user wants hardened. Tools
write crashers, fail files, and example databases into the copy, and the adapter copies out the ones
it reports. Go gets a `workTree` of its own, of the whole module set, since a module may `replace`
another by relative path. TypeScript gives the copy a `node_modules` of links to
the installed packages, because vitest writes its caches into that directory; a workspace package that
is in the copy is linked to its copy. The shared copying
moves from the Python adapter into `internal/adapterkit`.

*Alternative rejected:* run in place and move crashers out afterwards. A kill between the two leaves
the tree dirty, and an edit made during a five-minute campaign changes the code under test.

*Alternative rejected:* `git worktree add`. It omits uncommitted changes and writes to the
repository's worktree list.

### 2. Adapter subcommand

```
campaign --scope <file> --budget <duration> --seed <uint64> --out <dir> --crashers <dir> [--coverage-cache <dir>]
```

The response is JSON, validated by `adapter-campaign.schema.json`:

- `targets[]`: `name`, `path`, `found_by` (`coverage` or `name`), `status` (`ran`, `failing`, or
  `not-run`), `reason`, `seconds`, `runs`, and optional `inputs`. A target that `ran` has at least one run and no
  `reason`; the others have a `reason` and no runs.
- `crashers[]`: `target`, `path`, `counterexample`, `reproduce`, `reproduced`, optional `seed`,
  optional `file` (a path under `--crashers`), and optional `note`, which explains a missing
  artifact or a failed replay and ends up in the finding's detail.
- `tool_versions`, `pinned_by`, `untracked`, and `environment`, as in `adapter-run`.

Seeds are decimal strings, since a 64-bit integer loses precision in jq and JavaScript. `campaign`
starts at protocol 0. The client also rejects a duplicate target (same path and name), a crasher whose target did not
run, and a second crasher for one target.

`describe` gains an optional `"campaign": true` and moves to protocol 3. `describe` rejects unknown
properties, so an older `assure` would otherwise report a schema violation instead of "install
assure and its adapters from the same release". The other subcommands keep their protocol numbers.

*Alternative rejected:* `run CAMPAIGN --scope`. `run` takes objectives from the catalog, and a
campaign is deliberately not one.

### 3. The core owns the clock and the seed

`assure` draws one 64-bit seed from `crypto/rand` and passes it to every adapter, which derives each
run's seed from it, the target, and the run number. The TypeScript adapter derives a non-negative
31-bit seed, which fast-check prints back unchanged, so Decision 6 can compare the two. Languages run one after another, because Go
fuzzing alone uses every core and a parallel run would shrink every share unpredictably. Each
language gets the remaining budget divided by the languages left, so unused time carries over. The
core kills an adapter 60 seconds after its share ends. A language whose adapter cannot run a campaign
gets no share. One whose turn comes after the budget is spent is reported as not fuzzed.

An interrupted campaign writes the findings of the languages that finished and reports the others as
not fuzzed. If none finished, the last campaign's findings stay.

Killing the adapter must also kill its test processes. `invoke` in `adapterproto` kills only the
adapter today, so `campaign` starts it in its own process group and signals the group, on timeout and
on SIGINT, SIGTERM or SIGHUP: a closing terminal does not signal another group. SIGHUP stays ignored
under `nohup`. The adapters' children stay in that group. The group gets SIGTERM, 5 seconds
to delete the copy, then SIGKILL. SIGKILL also goes to the group after a normal exit, in case a test
process outlived the adapter. A response from an adapter that exited 0 is kept even if such a process
still held its stdout. Where there are no process groups (Windows), `campaign` returns an
error.

### 4. Discovery

One pass per language, with the fixed `HEAD` seed, produces a map from target to the lines it runs.
A target is selected when its lines intersect the scope.

| Language | Candidate targets | Lines per target |
|---|---|---|
| Go | `Fuzz*` functions, and `Test*` functions whose body calls `rapid.Check` or `rapid.MakeCheck` | one instrumented test binary per package (`go test -c -cover -coverpkg=./...` and the manifest's other modules), run once per target |
| Python | the properties pytest collects in the units holding scoped files, selected by the adapter's plugin | one run with `--cov-context=test`, as mutation does |
| TypeScript | test files that import `fast-check` or `@fast-check/vitest` | one `vitest run --coverage` per file |

A line that runs only while a module is imported does not count for TypeScript, or a test would reach
every file it imports. The adapter passes vitest its own reporter, which drops the project's coverage
filters and thresholds and records the errors that vitest's JSON report leaves out. The reporter also
keeps vitest from running other files whose path contains the target's, and turns hook timeouts off in
the projects of a config, which the command line does not reach.

A TypeScript target is a test file, because vitest reports coverage per run, and running each test
separately would multiply its startup cost. A crasher still names the failing test. A Go property
that reaches rapid only through a helper is not found; `reference.md` says so.

The Python plugin selects properties itself, because `-m hypothesis` would replace a `-m` in the project's
options and run tests the project leaves out, such as those that need a database.

A failing Go test writes an empty coverage profile, so the lines it runs are unknown. The Go adapter
therefore reports every target that fails with its fixed seed, not only those in scope. A package
whose test binary does not build has its targets reported as `not-run`, and the map is not cached.

The map covers the whole unit, not just the scope, so it can be cached. The core passes
`--coverage-cache <state dir>/fuzz/coverage/<commit>/<sha256 of the adapter>` only when
`git status` is clean for the whole repository, since the copy holds all of it, and deletes the
directories of other commits. It checks again when the adapter returns and deletes the map if the tree or
`HEAD` changed, because the copy is made after the first check. The map also records why a target
failed with its fixed seed, so a second campaign on the commit still reports it as `tests-failing`, and whether
a failing target's lines were lost with its worker, in which case it is reported whatever the scope.

When the coverage tool is missing, the adapter uses the pairing `VER-ROBUST-FUZZ` uses and sets
`found_by: name`. For Go that never happens, since coverage ships with the toolchain.

*Alternative rejected:* static reachability from an import graph. It selects every target that
imports a module, which for a pipeline is nearly all of them.

### 5. Spending a target's share

A shared scheduler in `adapterkit` divides the time left by the targets left, before each target. If
that is under 5 seconds, it shuffles the targets with the campaign seed, moves the ones near the scope to
the front, and keeps as many as fit. Shuffling keeps the same targets from being dropped every time. A
target is near when it is in the directory of a scoped file, or paired with one by filename, which is how
a Python fuzz file under `tests/` qualifies.

- **Go fuzz targets** get one `-test.fuzz='^X$' -test.fuzztime=<share> -test.fuzzminimizetime=10s` run
  of a binary built with `go test -c -fuzz`, so instrumented builds don't use up a share. That is one run, and `inputs` is the last `execs` count.
- **Properties** run in rounds until the share ends, each a new process with a new seed. This is the
  only method that works for all three tools, since neither Hypothesis nor rapid has a time budget
  and fast-check's needs a project change.

Where the tool allows it, rounds grow so that process startup doesn't dominate. The first round uses
the tool's default count; each later one aims for a quarter of the time left, at the rate measured so
far. rapid takes the count from `-rapid.checks`, and shrinks for at most a quarter of the time left, so
a failure is rarely cut off by the deadline. For Hypothesis, the adapter loads a small pytest
plugin that registers a profile with `deadline=None` and that count. A property's own `@settings`
win over the profile, so it only gets more rounds. Rounds stop growing at 50,000 examples, because
Hypothesis keeps every example it tried in memory. The profile also turns health checks off, and the
plugin turns `pytest-timeout` off: both measure time, so a loaded machine would report them as crashers.
fast-check rounds never grow.
Vitest's test and hook timeouts are off, for the same reason as `pytest-timeout`.

The same plugin seeds each round, by setting `_hypothesis_internal_use_seed` on every collected
property and on the `RuleBasedStateMachine` classes in its module. The attribute is private, but both
public ways to set a seed turn off the example database that Decision 6 relies on. If a collected
property lacks the attribute, the plugin fails the round with a message naming the Hypothesis
version, so a rename upstream cannot silently leave rounds unseeded.

A round still running when the share ends is killed and not counted.
An input that makes the code loop forever is therefore not reported. Vitest's workers are killed with it:
one whose test never yields outlives vitest, and would take a core from the targets after it.

*Alternative rejected:* one round with a very large count, killed at the end. A killed run reports no
statistics, so a target that had passed a million inputs would look like one that ran none.

*Alternative rejected:* choose from all targets alike. In this repository nearly every target loads a
manifest and so reaches `internal/decode`; a 2-minute campaign on it ran 13 of 112 targets and neither
`FuzzYAML` nor `FuzzJSON`. The cost is that a short campaign may never run a distant target.

### 6. Crashers: what is saved, and the command

A target stops at its first failure. The adapter saves the artifact under `--crashers`
(`<state dir>/fuzz/crashers/<language>/`) in a directory named by a hash of the target and the
artifact, then replays it once in the copy.

| Tool | Saved | Reproduce command |
|---|---|---|
| Go fuzz | the corpus file | copy the file to `<package>/testdata/fuzz/<Target>/`, then `go test -run '^X$/^<hash>$' ./<package>` |
| rapid | the fail file, or only the seed when rapid wrote none | `go test ./<package> -run '^X$' -rapid.failfile=<file>` |
| Hypothesis | the example database | `HYPOTHESIS_STORAGE_DIRECTORY=<dir> <venv>/bin/python -m pytest --hypothesis-profile=default <node id>` |
| fast-check | a text file with the command and the counterexample, since the next campaign replaces `findings.json` | `ASSURE_SEED=<seed> vitest run --testTimeout=0 <file> -t <test>` |

Only the Go fuzz command writes to the tree, because `go test` replays a corpus file from nowhere
else. The user runs it, or `/assure:bugfix` does when it adds the regression test.

A seed alone does not reproduce a Hypothesis failure: the default profile may stop before the
example that failed. The database holds the example itself. Hypothesis saves it when it is found, so
it also survives a kill during shrinking; the adapter then replays the database and reports whatever
example it holds. The adapter's replay passes no seed, for the reason in Decision 5.

A project can turn the database off itself. With `@settings(database=None)` nothing is saved. `@seed`,
or `--hypothesis-seed` in `addopts`, is overridden during rounds, so the example is saved, but turns the
database off again when the user runs the command. In both cases the failure is reported with
`reproduced: false`, its counterexample, and the reason. An input that ends the pytest run, by a crash,
`os._exit` or `KeyboardInterrupt`, is reported the same way, with pytest's last output as its
counterexample.

A fast-check unit whose setup file doesn't read `ASSURE_SEED` draws its own seed. The adapter
compares the seed fast-check prints with the one it passed. When they differ, the finding's detail
says the setup file must read `ASSURE_SEED` and gives the printed seed and counterexample.
A replay counts as reproduced only when the same test fails on the same counterexample.

The target is the test file, so the counterexample starts with the failing test's name. An unhandled
error or a dead worker is a crasher too, with vitest's error as its counterexample. So is a hook that
first fails in a round; one that fails in discovery leaves the file `not-run`.

A unit that holds another can list the inner unit's test files too. Each file is reported once, and the
inner unit's result wins, unless only the outer unit can run the file.

### 7. Findings

Output goes to `<state dir>/fuzz/findings.json`, apart from `audit/`, which `assure audit` deletes.
The `audit-findings` schema gains, without a version change since every addition is optional:

- kind `crasher`, which requires `path`, `target`, and `reproduce`, and allows `input_file`;
- a top-level `campaign` object with `budget_seconds`, `seed`, and `targets`, a list per language.

`detail` holds the counterexample, capped as adapter text already is. The finding ID hashes the
target and counterexample. A campaign replaces `findings.json` but never deletes from `crashers/`:
random inputs may not find the same bug twice.

`fuzz/.gitignore` ignores the whole directory. `assure evaluate` counts untracked files as changed, so
in a repository that does not ignore the state directory a campaign would otherwise alter its report.

### 8. Changed-set scope

`--changed-from` and `--merge-base-with` reuse `evaluate`'s names and `MergeBase`. `AddedLines`
supplies the ranges, and the paths go through the same classification as named ones. The default is
`HEAD`, as in `assure check --fast`.

## Risks / Trade-offs

- [The copy lacks ignored files a test needs, such as a local data file] → the target fails in
  discovery and is reported as `tests-failing`, whose detail names the copy.
- [An absolute symlink into the repository still points at the original in the copy, so a test that
  writes through it changes the work tree] → not handled. Relative symlinks stay inside the copy.
- [Discovery eats most of a short budget in a large repo] → the cache removes it from the second run
  on a clean commit. The summary prints discovery time, so the user can raise `--budget`.
- [Copying a large repo is slow] → only tracked and untracked, non-ignored files are copied. The time
  counts against the budget, so it is visible.
- [`crashers/` grows without limit] → entries are small, and the summary prints how many are saved.
- [A virtualenv's editable install imports the original code instead of the copy] → the Python
  adapter's `probeTree` already detects this and fails closed.
- [A clean tree can still have different installed dependencies than when coverage was cached] → a
  stale map can pick the wrong targets or repeat a `tests-failing` finding that no longer holds, but
  never invent a crasher. Deleting `<state dir>/fuzz/coverage` clears it.

## Migration Plan

Release as a minor version with `assure` and all three adapters together. A mixed install fails with
the existing protocol mismatch message. Rolling back means installing the previous release; the
`fuzz/` state directory is ignored by it.
