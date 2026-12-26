# Tasks

## 1. Tool spikes

Each settles a claim design.md rests on. If one fails, update design.md before the group that uses it.

- [x] 1.1 In a scratch vitest project whose `include` leaves the driver out, run a generated driver file that imports a `.sensitivity.ts` declaration through a path alias, with coverage; verify the driver runs and the coverage names the lines `run` executes (Decision 2)
- [x] 1.2 In a scratch Go module, build a generated driver into the instrumented test binary for a declaration in `package x` and one in `package x_test`; verify both run and write coverage (Decision 2)
- [ ] 1.3 In a scratch Python project, run a driver script under the coverage tool on a declaration that uses `Decimal`; verify the stepped values are exact and the lines are recorded, then kill it partway and verify the completed lines of output are readable (Decision 2)

## 2. Schemas and protocol

- [ ] 2.1 Add `sensitivity` to `adapter-describe` at protocol 4, and `kind`, the step counts, and `measurements` to `adapter-campaign` at protocol 1 (Decision 3), in the schemas, `adapterproto`, and all three adapters; verify with a valid fixture per shape, an invalid one per constraint, and that an adapter on the old protocol gives the "same release" message
- [ ] 2.2 Reject in the client a measurement whose target did not run, a duplicate, and a non-finite value; verify each with a fake adapter
- [ ] 2.3 Add the `sensitivity` kind and object to `audit-findings` (Decision 5); verify existing fixtures still validate and a `sensitivity` finding without its object does not
- [ ] 2.4 Add `expected-sensitivity.schema.json` (Decision 6); verify an entry with both `output` and `fails`, or neither, is rejected

## 3. Core

- [ ] 3.1 Add the size and ranking functions in `internal/core` (Decision 4); verify with property tests that size is between 0 and 2, is unchanged by swapping base and value, and that no unreported change is larger than a reported one, plus the scenarios under "Change size" and "Ranking"
- [ ] 3.2 Load `expected-sensitivity.yaml` from the config directory, for both types of manifest; verify the scenarios "Known cap", "Known change grows", "Known failure", and "Invalid file", and add a fuzz target for the parser
- [ ] 3.3 State in `plugin/skills/assure-testing/SKILL.md` that agents propose entries for `expected-sensitivity.yaml` and may not edit it, as it does for `coverage-resolutions.yaml`; verify with an assertion in `skills_test.go`
- [ ] 3.4 Turn measurements into findings in `internal/app`, with failed steps, stable IDs, and stale entries; verify with fake adapters the scenarios under "Failed steps", "Finding content", and "Stale expected entries"
- [ ] 3.5 Print each sensitivity target's step counts and each stale entry in the `assure fuzz` summary; verify the exit status is unaffected and "Adapter without sensitivity support" holds
- [ ] 3.6 Document the file and the kind in `CHARTER.md`, and add a how-to to `plugin/README.md`; verify its commands run as written

## 4. Shared adapter code

- [ ] 4.1 Read the driver's result lines, ignoring a partial last line, and compare the two runs of each base point; verify the scenario "Output depends on the clock" and a file cut off mid-line
- [ ] 4.2 Order selected sensitivity targets first in the scheduler without changing which targets are chosen; verify the scenarios under "Scan within the campaign budget"

## 5. Python adapter

- [ ] 5.1 Classify `*_sensitivity.py` as `test` and leave it out of every objective's test selection; verify the scenario "Declaration added in a fix commit" and that mutation skips the file
- [ ] 5.2 Add the driver, discovery by coverage, and pairing by name; verify the scenarios under "Target declaration", "Perturbation", "Base point failures", and "Pairing without coverage"
- [ ] 5.3 Return measurements from `campaign` and document the file in `reference.md`, including how to choose points and steps; verify the reference's example runs as written and the work tree is unchanged

## 6. Go adapter

- [ ] 6.1 Find `Sensitivity*` functions with the declared signature, and report one with another signature as `not-run`; verify `VER-FAIL-ON-BASE` does not select the file
- [ ] 6.2 Add the generated driver and discovery; verify the same scenarios as 5.2 except "Pairing without coverage" and "Exact input types", for both package clauses
- [ ] 6.3 Return measurements from `campaign` and document the file in `reference.md`; verify as in 5.3

## 7. TypeScript adapter

- [ ] 7.1 Classify `*.sensitivity.*` as `test` and leave it out of every objective's test selection; verify as in 5.1
- [ ] 7.2 Add the generated driver, discovery, and pairing by name, including an async `run`; verify the same scenarios as 5.2 except "Exact input types"
- [ ] 7.3 Return measurements from `campaign` and document the file in `reference.md`; verify as in 5.3

## 8. Skills

- [ ] 8.1 Teach `plugin/skills/audit/SKILL.md` the `sensitivity` kind: compare the size with the median, then either propose an `expected-sensitivity.yaml` entry for the human to approve or hand a bug to `/assure:bugfix`; add it to `destinations.md`; verify the test that the skill names every kind passes

## 9. Integration

- [ ] 9.1 Add a gated qualification case per language with an off-by-one window boundary that no fuzz target catches; verify `assure fuzz --budget 30s` ranks it first for its output, and that `assure evaluate` gives the same report before and after
- [ ] 9.2 In a scratch repository, interrupt a campaign during a scan; verify `git status --porcelain --ignored` is unchanged and no process remains
- [ ] 9.3 Verify `go vet ./...`, `go test -count=1 ./...`, and the gated qualification suite pass

## Workflow follow-up

- Release with `fuzz-campaign` if that has not shipped yet, so users see one protocol change.
