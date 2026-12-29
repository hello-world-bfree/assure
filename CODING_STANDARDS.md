# Coding standards

Rules for the Go code in this repository that need a reader's judgment. A rule that a linter or a
test can check belongs in `.golangci.yml` or `repo_test.go`, not here. The design invariants are in
[DESIGN.md](DESIGN.md#design-invariants), and the rules for agents are in [CLAUDE.md](CLAUDE.md).

These rules win over general advice about code smells.

## Comments

- Comment only what the code cannot say: a measurement a value was fitted to, an alternative that was
  tried and rejected, a tool's undocumented behavior, or a consequence not visible from the line.
- A doc comment passes the same test. An exported name does not need one.
- Keep it to one line unless the evidence needs more. Longer reasoning goes in the commit body.
- `//nolint` names the linter and gives the reason on the same line.

```go
// Gremlins' default of one worker per CPU starved test runs past the timeout on a 12-core
// machine (33 of 47 mutants TIMED OUT, hiding 3 survivors); 2 measured clean.
const workers = 2
```

## Data and functions

- Prefer plain structs, and functions that take and return them.
- Add an interface to production code only when it has two implementations there. When one behavior
  varies, pass a function.
- Map a fixed set of names to values or functions with a table, as `runners` and `strykerStatus` do.
- A `switch` over a kind is fine, and so is the same `switch` in two places. Do not replace it with
  polymorphism.
- Package-level variables are never changed after initialization.
- Add a parameter, option, or exported name when something uses it, not before.

## Packages

- `cmd/assure` parses arguments and prints. Behavior goes in `internal/app`, and rules that decide a
  verdict go in `internal/core`.
- `internal/core` does not import `internal/app`, `internal/adapterproto`, or `internal/hookio`.
- `internal/decode` and `internal/scratch` import no other package of this module.
- Logic that two adapters need goes in `internal/adapterkit`, unless it depends on a language.
- The adapters repeat a structure on purpose: each has its own `runTests`, `runMutation`, and
  `runCampaign`. The same name in three adapters is not duplication. The same language-neutral body is.

## Decisions and side effects

- Code that decides takes its inputs as values. The caller supplies the date, the seed, and the file
  contents, as in `Evaluate(m, ref, date)` and `parseManifest(file, data)`.
- Parse external input once, at the edge, into a typed value. `map[string]any` does not travel past the
  function that decodes it.

## Errors

- Unknown input is an error, never a default. A tool status that no table lists fails the run.
- An error names what failed: the file, the command, or the value. Wrap a cause with `%w`.
- A message the user can act on says what to do next.
- Code that drops an error on purpose says why in a comment.
- `panic` is only for data compiled into the binary that turns out to be invalid.

## Tests

- A test's name states the behavior: `TestShimIsInertWithoutManifest`, not `TestShim2`.
- A failure message gives the actual and expected values. When the reason for the expectation is not
  obvious, it gives that too.
- Use a property test when the rule holds for a whole range of inputs, and pin the known edge cases
  beside it.
