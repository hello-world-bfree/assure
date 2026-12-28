# assure: design

What assure is, the rules its code keeps, and the formats it reads and writes. It is a personal
tool with one maintainer. Change this file whenever a decision changes.

## Purpose

Verify software in proportion to how much its failure matters, in any language, and help coding
agents meet that bar while they work. assure verifies code through tests, mutation and fuzzing. It
does not restrict who edits what.

Its objectives and evidence model come from RTCA DO-178B (criticality levels, objectives tables,
structural coverage resolution, tool qualification), NASA NPR 7150.2D and SQLite's testing
practice. The formal-methods objectives draw on RTCA DO-333 and AWS Cedar. The paperwork of those
standards is left out.

The parts:

- **`assure`**: a Go CLI that reads a manifest, a catalog of objectives, evidence, waivers and
  coverage resolutions, and decides pass or fail per objective.
- **Adapters** (`assure-adapter-<lang>`): executables that classify files, run tools and emit
  normalized evidence over a small JSON protocol. Go, Python and TypeScript exist.
- **The catalog**: language-neutral objectives, embedded in the `assure` binary.
- **The Claude Code plugin**: two hooks, three optional subagents, and skills.

## Design invariants

Tests and code cite these by number, so a number is never reused.

1. **The plugin and the core contain no language knowledge.** The plugin calls `assure`, and
   `assure` asks adapters. Adding a language changes neither.
2. **Pass/fail is deterministic.** No LLM takes part in a verdict. Model judgment may produce
   findings.
3. **`assure evaluate` decides the same way everywhere**, on a laptop or in CI. The hooks are early
   warning.
4. **Adapters emit evidence; the evaluator decides.** No thresholds live in adapters.
5. **Fail closed.** Missing or malformed evidence fails a required objective unless a valid waiver
   covers it.
6. **The gate measures the code, not the developer.** A weakened test still has to survive the
   objectives: mutation, not coverage, is the quality signal on changed code; a fix's tests must
   fail on the base commit; an expired waiver fails evaluation.
7. **Every objective is computable from evidence.** A check that cannot be computed does not belong
   in the catalog.
8. **Reproducible.** Every result is tied to a commit SHA and toolchain versions.
9. **Hooks are fast.** SessionStart takes under 3 s. The Stop hook's fast check aims for under 2
   minutes and is stopped at 150 s.
10. **Standard formats first.** JUnit XML, LCOV and the Stryker mutation-testing-report schema come
    before anything custom.

## Non-goals

- Certification or regulatory compliance.
- MC/DC instrumentation for languages that lack it. Mutation is the declared alternative.
- Restricting or recording who edits what. Edit-blocking hooks, protected files, edit records and
  review approvals were built and then removed.
- Code-shape rules such as lint and complexity. The repository's own linter owns those.
- Dashboards and reporting across repositories.
- Agent harnesses other than Claude Code in the plugin. The CLI stays harness-neutral.

## Releases

One `v0.N.x` tag versions `assure` and every adapter. A hook-protocol change needs a minor bump.

Before tagging, commit and run every test locally:

```
mise run release-check
```

It includes two things that a push does not run:

- `TestCampaign`, which fits a fuzz campaign into a time budget. A shared runner is sometimes too slow for it,
  so CI sets `ASSURE_SKIP_TIMED`.
- Qualification, which runs the built adapters against repositories with seeded bugs, so an adapter that
  lets a bug through fails it. A plain `go test ./...` skips it. To repeat it on a clean machine, run
  `gh workflow run ci.yml --ref master`.

Nothing enforces this check: CI does not know whether it ran.

## Choosing a level

Guidance, not an objective: `assure` never checks which level a component was given.

A component's level is its **consequence** of failure crossed with its **recoverability**. The
three schemes assure draws on all set a level from consequence plus a second factor:

- IEEE Std 829 integrity levels: consequence (catastrophic, critical, marginal, negligible), with
  whether a workaround exists as the second factor (Hyde, *Write Great Code, Vol. 3*, §12.1.2).
- ISO 26262 ASIL: severity × exposure × controllability (*Functional Safety for Embedded
  Systems*, §1.2.2).
- IEC 61508 SIL: set by risk assessment, using a risk matrix or risk graph (*The Safety Critical
  Systems Handbook*, 4th ed., §2.1.3 and, for the machinery-sector BS EN 62061, §9.3.1).

**Consequence**: what a wrong result costs if it reaches production.

| Consequence | Examples |
|---|---|
| Severe | money moved wrongly; data lost or corrupted; security or privacy breach |
| Serious | a core user flow fails or returns a wrong answer |
| Minor | a secondary feature degrades |
| Negligible | cosmetic defects; internal tooling |

**Recoverability**: whether the failure is caught or undone before it does harm. A failure is
*recoverable* when it is visible and reversible, or a workaround exists (IEEE 829's workaround,
ASIL's controllability). It is *unrecoverable* when it is silent or irreversible.

| Consequence | Unrecoverable | Recoverable |
|---|---|---|
| Severe | A | B |
| Serious | B | C |
| Minor | C | D |
| Negligible | D | D |

How often the code runs (ASIL's exposure, the likelihood axis of a risk matrix) does not lower
the level: a billing path that runs once a month still moves money.

ASIL decomposition, which assigns a lower ASIL to each of two redundant, independent
implementations of one function (*Functional Safety for Embedded Systems*, §6.3), is not
adopted. It depends on independent redundant channels. One code path verified by tests is not
two independent implementations.

## Starter catalog (v0)

`catalog/v0/objectives.yaml` is authoritative.

| ID | Intent | A | B | C | D |
|---|---|---|---|---|---|
| VER-TESTS-PASS | Tests pass, with race detection and shuffling where supported | req | req | req | req |
| VER-MUTATION-CHANGED | Mutation score on changed code meets the threshold (A 80, B 65, C 50) | req | req | adv | – |
| VER-FAIL-ON-BASE | A fix's tests fail on the base commit | req | req | req | adv |
| VER-ROBUST-FUZZ | Fuzz targets exist and ran for input-handling code | req | req | adv | – |
| VER-COVERAGE-RESOLUTION | Uncovered code has a resolution (missing test, missing requirement, dead, deactivated) | req | adv | – | – |
| FM-COMPLETE | The Lean model builds with `--wfail`, has no `sorry`, and passes the axiom audit | adv | adv | adv | – |
| FM-AXIOMS | Axioms used are within propext, Classical.choice and Quot.sound | adv | adv | adv | – |
| FM-RECHECK | An independent kernel re-check passes | adv | adv | adv | – |
| FM-TRACE | Each requirement maps to a theorem in the challenge file | adv | adv | adv | – |
| FM-LINK | Tests linking the model to the code show no mismatch on the same commit | adv | adv | adv | – |

FM-* objectives apply only to components that declare `formal:`. No adapter produces their evidence
yet, so they stay advisory. A proof about a model is not a proof about the code: without FM-LINK,
Lean evidence says nothing about the implementation.

## File formats (v0)

The JSON Schemas in `schemas/` are authoritative.

The files under `.assure/` marked *yours* hold your decisions, so an agent proposes entries and leaves the
edit to you. Nothing enforces that. For a user-level manifest they sit beside it, and run state goes under
the git directory.

**Manifest** — `assurance.yaml` in each repository that uses assure, or a user-level manifest:

```yaml
version: 0
catalog: v0
languages: [go]                                    # runs assure-adapter-go from PATH
components:
  - path: internal/billing/**
    level: A
  - path: internal/chat/**
    level: B
    inputs: true                                   # optional: handles external input (fuzzed)
  - path: cmd/tools/**
    level: D
  - path: internal/ledger/**
    level: A
    formal:                                        # optional: Lean model of this component
      model: formal/Ledger                         # lake package
      challenge: formal/Ledger/Challenge.lean      # trusted theorem statements
      spec: formal/Ledger/Spec/**                  # optional; trusted definitions
      link: conformance                            # conformance | drt | none
      code: [internal/ledger/**]                   # optional; changes here bring FM-LINK into scope
default_level: C
```

Path → level resolution: a path takes the level of the matching glob with the most literal
(wildcard-free) segments. Ties go to the stricter level, and commands that load the manifest warn on every tie.
`internal/billing/**` (2 literals) beats `internal/**` and `**/billing/**` (1 each); if only the
latter two match, the stricter of their levels applies. Unmatched paths take `default_level`.

**Catalog objective** — `catalog/v0/objectives.yaml`:

```yaml
- id: VER-MUTATION-CHANGED
  title: Tests on changed code kill mutants
  source: [DO-178B 6.4.4.2 (alternative to MC/DC)]
  levels: { A: required, B: required, C: advisory }
  evidence: mutation.report
  threshold: { A: 80, B: 65, C: 50 }
  implementations:
    go: gremlins
    typescript: stryker
  alternative_for: VER-STRUCT-MCDC
  required_operators: [AOR, ROR, LCR]
```

Optional `required_operators` names the mutation operator classes (`AOR`, `ROR`, `LCR`, `ABS`,
`UOI`) every adapter must generate for the objective. An adapter whose `describe` entry does not
list them all fails the objective without running its tool.

Optional `applies_to: formal` restricts an objective to components that declare a `formal:` block;
`applies_to: inputs` restricts it to components that declare `inputs: true`;
`applies_to: fix` restricts it to changes with a commit, between the ref and `HEAD`, whose subject
has the Conventional Commits type `fix` (`fix:`, `fix(<scope>):`, either with `!`; case-insensitive).

**Waiver** — `.assure/waivers.yaml` (yours):

```yaml
- objective: VER-ROBUST-FUZZ
  scope: internal/chat/legacy/**
  rationale: Legacy parser scheduled for removal in Q4
  approver: hello-world-bfree
  expires: 2026-12-31
```

A waiver is active through its `expires` date (UTC calendar date). An active waiver suppresses
located findings of its objective in files matching `scope`, and suppresses an unlocated failure or
missing evidence only when `scope` matches every changed file at a level where the objective
applies. Any expired waiver fails `assure evaluate`, whatever its scope; the Stop fast check ignores
expired waivers because the edit is yours to make.

**Report** — `.assure/state/report.json`, written by `assure evaluate` (schema
`schemas/report.schema.json`): commit, base ref and SHA, evaluation date, catalog version, adapter
tool versions, and one status per applicable objective and language (`pass`, `fail`,
`advisory-fail`, `waived`), with details and applied waivers. The markdown summary is rendered from the report alone, so a
stored report reproduces it.

**Mutation** — `mutation.report` evidence is a Stryker mutation-testing report. `Killed` and
`Timeout` mutants are detected; `Survived` and `NoCoverage` are undetected; compile and runtime
errors are invalid; `Ignored` is left out; `Pending` fails the objective. Per level, over mutants
outside active waivers' scopes, the score is detected ÷ (detected + undetected), and the catalog
threshold is a floor: the level passes when `100 × detected ≥ threshold × valid`, or when it has no
valid mutants.

**Fail-on-base** — `test.fail_on_base` evidence is JUnit from running, against the base commit, the
top-level tests the change added or modified. It passes only when it has at least one case and every
case failed; a passing, skipped, or erroring case (including base code that does not compile with
the new tests) fails it.

**Fuzz** — `fuzz.run` evidence is JUnit from running each changed package's fuzz targets over their
committed seed corpus only, one suite per package, with an `assure.source` property per changed
source file. Each changed file in an `inputs: true` component fails when no suite names it, its suite
has no cases, or any case did not pass. `ci/fuzz-nightly.sh` is a separate script for
coverage-guided fuzzing of a Go module; no workflow in this repository runs it. Each target
that writes a new failing input opens a `fuzz-crasher` issue, or comments on that target's open one,
holding the input, the command that re-runs it, and the path to commit it under. Its result
feeds no objective (it depends on wall-clock time).
`assure fuzz` runs fuzz and property targets on demand with a new random seed for a fixed time. It
runs the targets that execute a line in the scope, wherever they are, in a copy of the work tree. Its
findings go to `<state dir>/fuzz/findings.json` and feed no objective either: its inputs are random
on purpose.

**Sensitivity** — a repository can declare a calculation with base points, a step for each input, and a
run function. `assure fuzz` moves one input at a time up and down by its step, and reports the 3 largest
changes to each output, plus every step that fails, as `sensitivity` findings. The size of a change is
`|value − base| / max(|value|, |base|)`. `.assure/expected-sensitivity.yaml` (yours) holds `{path,
target, point, input, direction, rationale, approver}` entries, each with `fails: true` or with `output`
and `max_change`. An expected failure, or a change no larger than its `max_change`, is not reported, and
the next largest change takes its place. The summary names each entry that a completed scan did not
produce. These findings feed no objective, and `assure evaluate` does not read the file.

**Coverage resolution** — `coverage.resolution` evidence is LCOV with `FN` records.
`.assure/coverage-resolutions.yaml` (yours) holds `{path, function, resolution, rationale,
approver}` entries, `resolution` one of `missing-test`, `missing-requirement`, `dead`, `deactivated`.
Each added line with zero hits must fall in a function that has a resolution. Resolutions key on the
function name, never the line, and do not expire; one whose function is gone is reported as
removable. "Verdict" is reserved for gate decisions (invariant 2).

**Adapter protocol v0** — subprocess, JSON on stdin/stdout:

```
assure-adapter-go describe            → {protocol:4, languages:["go"], claims:[..], patterns:{test:[..], generated:[..], fuzz_corpus:[..], config:[..]}, objectives:{<id>:{tool, fast?}}, reference?:"go", campaign?:true, sensitivity?:true}
assure-adapter-go classify  <paths>   → {protocol:0, files:[{path, language, role}]}
assure-adapter-go run <objective> (--changed-from <ref> | --scope <file>) --out <dir> → {protocol:2, evidence:[{type, path}], tool_versions:{...}, pinned_by:{...}, untracked?:[..], environment?:{message}}
assure-adapter-go campaign --scope <file> --budget <duration> --seed <uint64> --out <dir> --crashers <dir> [--coverage-cache <dir>] → {protocol:1, targets:[{name, path, found_by, status, seconds, runs, inputs?, reason?, kind?, steps_run?, steps_declared?}], crashers:[{target, path, counterexample, reproduce, reproduced, seed?, file?, note?}], measurements:[{target, path, point, input, step, direction, outputs?:{<name>:{base, value}}, error?}], tool_versions:{...}, pinned_by:{...}, environment?:{message}}
assure-adapter-go tools --root <dir>  → {protocol:2, tools:[{name, version, pinned_by, install}], environment?:{message}}
assure-adapter-go reference          → Markdown (the testing reference named by describe.reference)
```

Every response except `reference` is an object carrying an integer `protocol`, and each
message is versioned on its own: `classify` carries `0`, `campaign` carries `1`, `run` and `tools` carry `2`,
and `describe` carries `4`.
`assure` and its adapters are installed from the same release; a mismatch is an error naming both
numbers.
Each `run` gets its own temporary directory as `TMPDIR` and `GOTMPDIR`: `asr-*` in `ASSURE_TMPDIR`, else in
`/var/tmp`, which is on disk where `/tmp` can be in memory. `assure` deletes it when the run ends, times out, or
is stopped by a signal, after ending every process the adapter started. A directory whose `assure` was killed
outright is deleted by the next `run`; the processes of that run are not. A run whose files there pass 10 GiB
fails.
`pinned_by` maps each resolved tool to where its version was pinned (a repo-relative pin file, or
`default`); its keys are a subset of `tool_versions`', and the core treats each value as opaque.
`environment` means the adapter could not get the tools the objective needs; the response then
carries no evidence, and the objective fails outside the agent's reach. `tools` lists the resolved
version of every tool the adapter's objectives use, with one shell line installing it; `assure
tools --install-script` concatenates those lines so a developer and CI install the same versions.
When the root has no project of its own, the adapter lists the projects below it, so a tool can appear once
per lockfile: `name` and `pinned_by` together are unique. An install line runs from the root and changes
into the project's directory itself.
An adapter resolves its tools from the repository's own tracked pin files first, then from its
compiled defaults, accepts only exact versions inside the range its parsers were built against, and
fails closed when the binary on `PATH` reports a different version. Whether a lockfile counts as a
pin file is decided per adapter, against the rule that an agent-editable file cannot be the only
pin.
`claims` lists the files the adapter owns. A claimed file's role is the first matching pattern list
in the order `generated`, `fuzz_corpus`, `test`, `config`, and otherwise `source`.
`fast: true` marks an objective cheap enough for the Stop-hook fast check. Cost belongs to the tool
the adapter picks, so it lives here, not in the catalog. `run` exits 0 whenever it produced a valid
response, including when the tools found failures.
Schemas: `schemas/adapter-{describe,classify,run,campaign,tools}.schema.json`.

## Hooks

| Event | Calls | Effect |
|---|---|---|
| SessionStart | `context` | Gives the agent the level map and the applicable objectives |
| Stop | `check --changed --fast` | Blocks stopping while a fast objective fails |

- Claude Code treats a timeout, a missing binary, and any exit code other than 0 or 2 as
  non-blocking, so a hook can be skipped. `assure evaluate` is the check to rely on.
- `internal/hookio` is the only package that knows Claude Code's hook JSON. It recovers from every
  internal error in the Stop hook and blocks.
- After 3 blocks on the same failure the Stop hook lets the agent stop and tells the user. The
  message has to come from assure before Claude Code's own cap on blocks.
- A failure the agent cannot fix, such as a missing `assure` or an adapter that does not start,
  allows the stop with a message on the first attempt.
- The shim compares hook-protocol numbers, not release versions, because a build from a checkout
  carries a pseudo-version but speaks its tag's protocol.
- The manifest is resolved from `cwd`. `CLAUDE_PROJECT_DIR` stays at the session root inside
  worktrees.

## Ideas, not commitments

- A Lean adapter that produces the FM-* evidence. `formal/assure` holds a hand-written model of
  assure and its differential tests.
- A runner for deterministic simulation tests, built on the `assure fuzz` campaign.
- A Quint adapter that checks design models.
