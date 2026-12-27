# Go testing reference

How `assure-adapter-go` turns Go tests into evidence. Read this with the `assure-testing` skill; this
file covers only what is specific to Go.

- [Running tests](#running-tests)
- [Properties with `pgregory.net/rapid`](#properties-with-pgregorynetrapid)
- [Generators and assertions](#generators-and-assertions)
- [Native fuzz targets](#native-fuzz-targets)
- [Campaigns (`assure fuzz`)](#campaigns-assure-fuzz)
- [Sensitivity targets (`assure fuzz`)](#sensitivity-targets-assure-fuzz)
- [Mutation (`VER-MUTATION-CHANGED`)](#mutation-ver-mutation-changed)
- [Fail-on-base (`VER-FAIL-ON-BASE`)](#fail-on-base-ver-fail-on-base)

## Running tests

`VER-TESTS-PASS` runs, per module, for the packages with a changed file:

```sh
go test -race -shuffle=on -short -json ./pkg/...
```

Run the same flags locally before stopping. A test that passes only in one order, or only without
`-race`, fails here. `-short` is set, so a test that calls `testing.Short()` to skip slow work is
skipped in the fast check and still runs in CI.

`RAPID_SEED` is set from the `HEAD` commit for coverage, fuzz seeds, mutation, and fail-on-base, so
rerunning on one commit generates the same property inputs.

## Properties with `pgregory.net/rapid`

Prefer a property over a table of hand-picked cases. Generate the input space and assert what must
hold for every input:

```go
func TestRoundTrip(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		in := rapid.SliceOf(rapid.Byte()).Draw(t, "in")
		out, err := Decode(Encode(in))
		if err != nil || !bytes.Equal(in, out) {
			t.Fatalf("round trip: in=%x out=%x err=%v", in, out, err)
		}
	})
}
```

- `*rapid.T` does not satisfy `testing.TB`. A helper used from both kinds of test takes a small
  interface such as `interface{ Helper(); Fatalf(string, ...any) }`.
- A failing property writes a fail file under `testdata/rapid/`. Do not commit it; add
  `**/testdata/rapid/` to `.gitignore`.

## Generators and assertions

The rapid calls for the skill's generator and assertion rules. They are checked against rapid
v1.3.0's documentation and compiled, but the evals don't cover them; only the Python ones are
tested against agent runs.

```go
// Every member of a named set.
var separators = []string{"-", "_", ".", "/"} // the set the docstring names
var sku = rapid.Custom(func(t *rapid.T) string {
	parts := rapid.SliceOfN(rapid.StringMatching(`[A-C1-3]{1,4}`), 2, 4).Draw(t, "parts")
	return strings.Join(parts, rapid.SampledFrom(separators).Draw(t, "sep"))
})

// Values where the operation changes the result: whole seconds round and truncate alike.
var duration = rapid.OneOf(
	rapid.Just(0.0),
	rapid.Just(0.5),
	rapid.Map(rapid.IntRange(0, 1e7), func(ms int) float64 { return float64(ms) / 1000 }),
)

type routeCase struct {
	routes []string
	path   string
}

// Inputs where two rules both match: the path matches a literal route and a pattern.
var overlappingRoutes = rapid.Custom(func(t *rapid.T) routeCase {
	path := rapid.SampledFrom([]string{"/users/me", "/users/new"}).Draw(t, "path")
	routes := rapid.Permutation([]string{path, "/users/{id}", "/health"}).Draw(t, "routes")
	return routeCase{routes, path}
})

// Repeated keys: items drawn from a small base.
func repeated[V any](item *rapid.Generator[V]) *rapid.Generator[[]V] {
	return rapid.Custom(func(t *rapid.T) []V {
		base := rapid.SliceOfN(item, 1, 3).Draw(t, "base")
		return rapid.SliceOfN(rapid.SampledFrom(base), 0, 60).Draw(t, "items")
	})
}
```

For a documented tolerance, assert `math.Abs(got-want) <= 0.001` and print both values in the
failure message.

## Native fuzz targets

A parser, decoder, or any function over untrusted bytes gets a `Fuzz*` target:

```go
func FuzzDecode(f *testing.F) {
	f.Add([]byte(`{"a":1}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		_, _ = Decode(b)
	})
}
```

- Seeds come from `f.Add` and from the committed corpus at `testdata/fuzz/FuzzDecode/`. For every
  crasher you fix, commit its corpus file and add the same input with `f.Add`: fail-on-base runs only
  functions the change added or edited, so it does not check a corpus file alone.
- `evaluate` runs every target over its seeds with `go test -run '^Fuzz'`, without `-fuzz`. Coverage-
  guided fuzzing runs nightly in CI.
- A fuzz worker reruns `TestMain` with the parent's environment. A `TestMain` that narrows `PATH`
  makes fuzzing fail with "terminated without fuzzing: EOF"; pass settings through environment
  variables instead.

## Campaigns (`assure fuzz`)

A campaign runs, with new random inputs, every target that executes a line in the scope:

- each `Fuzz*` function;
- each `Test*` function whose own body calls `rapid.Check` or `rapid.MakeCheck`. A property that
  reaches rapid only through a helper is not found, so call `rapid.Check` in the test itself;
- each [sensitivity target](#sensitivity-targets-assure-fuzz), at its declared points instead of new
  random inputs.

A target may be in any package or module under the manifest root. Lines run in another process, such
as a binary the test starts, do not count.

Targets run in a copy of the repository's tracked and untracked files. A test that needs an ignored
file, or the `.git` directory, fails there and is reported as already failing. So is every target
that fails with its fixed seed, whatever lines it runs: a failing Go test records no coverage.

To turn a crasher into a regression test:

- **Fuzz target:** commit the saved corpus file as `testdata/fuzz/<Target>/<hash>`. The
  reproduce command copies it there. Add the same input to the target with `f.Add`, so that
  [fail-on-base](#fail-on-base-ver-fail-on-base) selects the target.
- **rapid property:** do not commit the fail file. Write a `Test*` function that calls the code with
  the drawn values in the counterexample and makes the property's assertion.

## Sensitivity targets (`assure fuzz`)

A sensitivity target finds the inputs where a small step changes a result far more than other steps do,
such as a cap, a rounding boundary, or an off-by-one in a date window. It is a function in a file named
`*_sensitivity_test.go`:

```go
package fees

func SensitivityFee() (points map[string]map[string]float64, steps map[string]float64, run func(map[string]float64) (map[string]float64, error)) {
	points = map[string]map[string]float64{
		"below_cap": {"amount": 24_999, "rate": 0.02},
		"small":     {"amount": 100, "rate": 0.02},
	}
	steps = map[string]float64{"amount": 1, "rate": 0.0001}
	run = func(p map[string]float64) (map[string]float64, error) {
		return map[string]float64{"fee": Fee(p["amount"], p["rate"])}, nil
	}
	return points, steps, run
}
```

- `points` names the base points. A campaign runs each one, then moves one input at a time up and down by
  its step, then runs the base point again.
- `steps` gives a positive step for each input to move. An input without a step keeps its base value.
- `run` returns named outputs. An error or a panic at a step is reported; at a base point, it stops the
  target. A target whose base point gives other outputs the second time is not reported on, so `run` must
  not read the clock or a random source. A clock that did not move between the two runs, such as a time in
  whole seconds, is not noticed.

Every input is a `float64`. A target that needs a fixed string or date closes over it.

Choose the points and steps so that a jump shows:

- Put a base point within one step of each boundary the code has. A jump between two steps is not seen.
- Pick steps that change the outputs by similar amounts. All steps of an output are ranked together, so
  one coarse step hides the others.
- Include a point far from any boundary. The median change is what a jump is compared with.

The 3 largest changes to each output are reported even when the code is right, so compare a change's
`change` with its `median_change`. A human records a jump that is meant to be there in
`expected-sensitivity.yaml`.

These functions are not tests: `go test` does not run them, and
[fail-on-base](#fail-on-base-ver-fail-on-base) does not select them. Keep `Test*` and `Fuzz*` functions
out of the file, and helpers that other test files use: fail-on-base removes a changed declaration file
from the base commit, and the package would not build there without the helper.

## Mutation (`VER-MUTATION-CHANGED`)

Gremlins mutates only lines changed since `--changed-from`. The score is
`(Killed + Timeout) / (Killed + Timeout + Survived + NoCoverage)`, against the level's threshold.

- Each mutant runs only its own package's tests. Code exercised only from another package's tests
  scores `NoCoverage`: put the test in the package that owns the code.
- Untracked files are not mutated. `git add` a new file to have it mutated locally.
- A surviving mutant means no test observes that line's behavior. Add an assertion that would
  change if the line changed; do not add a test that only executes the line.

## Fail-on-base (`VER-FAIL-ON-BASE`)

For a change with a commit whose subject is typed `fix` (`fix:` or `fix(<scope>):`), the adapter
extracts the module at the base commit, copies in the change's `_test.go` files, and runs the
top-level `Test*` and `Fuzz*` functions the change added or edited. Each must fail there.

1. Write the test first and run it on the unfixed code. It must fail for the reason the bug report
   gives, not because it does not compile.
2. Fix the code. The test passes.
3. The human commits with a `fix:` subject. Agents do not commit.

Pair every fix with a reproducing test. A fix that changes no test function passes with a note,
unless the manifest sets `require_fix_test: true`.

A test that calls a function the fix added does not compile on the base, and counts as an error, not
as a failure. Reproduce the bug through the API that already existed.

