# Spec Delta

## MODIFIED Requirements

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
