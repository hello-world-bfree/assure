# TypeScript testing reference

How `assure-adapter-typescript` turns vitest tests into evidence. Read this with the `assure-testing`
skill; this file covers only what is specific to TypeScript.

- [Running tests](#running-tests)
- [Seeding fast-check from `ASSURE_SEED`](#seeding-fast-check-from-assure_seed)
- [Properties with fast-check](#properties-with-fast-check)
- [Generators and assertions](#generators-and-assertions)
- [Fuzz files (`VER-ROBUST-FUZZ`)](#fuzz-files-ver-robust-fuzz)
- [Campaigns (`assure fuzz`)](#campaigns-assure-fuzz)
- [Mutation (`VER-MUTATION-CHANGED`)](#mutation-ver-mutation-changed)
- [Fail-on-base (`VER-FAIL-ON-BASE`)](#fail-on-base-ver-fail-on-base)

## Running tests

`VER-TESTS-PASS` runs, per unit (the directory holding `package.json`), the tests that import a
changed file, directly or through other modules:

```sh
npx vitest related --run --passWithNoTests --sequence.shuffle <changed files>
```

Run the same flags locally before stopping. A test that passes only in one order fails here. A test
file that fails to load (an import or syntax error) counts as an erroring test, not as no tests.

## Seeding fast-check from `ASSURE_SEED`

The adapter sets `ASSURE_SEED` from the `HEAD` commit for coverage, fuzz, mutation, and fail-on-base.
The vitest CLI cannot add a setup file, so the unit's vitest config must load one that reads it:

```ts
// vitest.setup.ts
import fc from "fast-check";

const seed = Number(process.env.ASSURE_SEED);
if (Number.isInteger(seed)) {
  fc.configureGlobal({ ...fc.readConfigureGlobal(), seed });
}
```

```ts
// vitest.config.ts
import { defineConfig } from "vitest/config";

export default defineConfig({ test: { setupFiles: ["./vitest.setup.ts"] } });
```

Spread `fc.readConfigureGlobal()`: `configureGlobal` replaces the global settings rather than merging
them. Without the setup file, reruns on one commit generate different inputs; nothing fails because
of it, but a mutant or a fail-on-base result can change between runs.

## Properties with fast-check

Use `fc.assert` with `fc.property` inside a vitest `test`:

```ts
import fc from "fast-check";
import { expect, test } from "vitest";
import { decode, encode } from "./codec";

test("decode inverts encode", () => {
  fc.assert(
    fc.property(fc.uint8Array(), (bytes) => {
      expect(decode(encode(bytes))).toEqual(bytes);
    }),
  );
});
```

A failing property prints its seed and shrunk counterexample. Keep the counterexample as a test under
a new name (see [Fuzz files](#fuzz-files-ver-robust-fuzz)), not as a pinned `seed`.

## Generators and assertions

The fast-check calls for the skill's generator and assertion rules. They are checked against the
fast-check documentation, but the evals don't cover them; only the Python ones are tested
against agent runs.

`fc.string()` defaults to `unit: 'grapheme-ascii'`, which is printable ASCII only. When the rule
names anything else, pass that set as the `unit`.

```ts
// Every member of a named set.
const part = fc.string({ unit: fc.constantFrom(..."ABC123"), minLength: 1, maxLength: 4 });
const sku = fc
  .tuple(fc.constantFrom("-", "_", ".", "/"), fc.array(part, { minLength: 2, maxLength: 4 }))
  .map(([sep, parts]) => parts.join(sep));

// Values where the operation changes the result: whole seconds round and truncate alike.
const duration = fc.oneof(
  fc.constant(0),
  fc.constant(0.5),
  fc.integer({ min: 0, max: 1e7 }).map((ms) => ms / 1000),
);

// Inputs where two rules both match: the path matches a literal route and a pattern.
const overlappingRoutes = fc.constantFrom("/users/me", "/users/new").chain((path) =>
  fc
    .shuffledSubarray([path, "/users/{id}", "/health"], { minLength: 3 })
    .map((routes) => ({ routes, path })),
);

// Repeated keys: items drawn from a small base.
const repeated = <T>(item: fc.Arbitrary<T>) =>
  fc
    .array(item, { minLength: 1, maxLength: 3 })
    .chain((base) => fc.array(fc.constantFrom(...base), { maxLength: 60 }));
```

For a documented tolerance, assert `Math.abs(got - want) <= 0.001`. Vitest's `toBeCloseTo` takes
a number of decimal digits rather than an absolute bound.

## Fuzz files (`VER-ROBUST-FUZZ`)

A parser, decoder, or any function over untrusted input gets a fuzz file next to its source:
`src/decode.ts` → `src/decode.fuzz.test.ts`. The adapter finds fuzz files only by that name, for
each changed source file, and runs them with `vitest run`.

```ts
import fc from "fast-check";
import { test } from "vitest";
import { decode } from "./decode";

test("decode never throws on arbitrary text", () => {
  fc.assert(
    fc.property(fc.string(), (text) => {
      decode(text);
    }),
    { examples: [["{\"a\":"], ["\u0000"]] },
  );
});
```

- Every crasher you fix becomes a test under a new name that runs the code on the counterexample.
  [Fail-on-base](#fail-on-base-ver-fail-on-base) selects only new names, so it does not check an
  `examples` entry added to an existing property.
- `examples` holds inputs the property must always try. Each entry is a tuple, one value per
  arbitrary. Examples run before generated inputs, on every run.
- The file ends in `.test.ts`, so `VER-TESTS-PASS` runs it too.

## Campaigns (`assure fuzz`)

A campaign runs, with new random inputs, every test file that imports `fast-check` or
`@fast-check/vitest` and executes a line in the scope. The file may be anywhere in the unit, if vitest
runs it with the project's own config. Its target is the whole file, so its example-based tests run
too.

- A file that reaches fast-check only through a helper module is not found.
- Lines that run while a module is imported do not count, unless they are inside a function the import
  calls.
- Lines that a `v8 ignore` comment covers do not count.

Without `@vitest/coverage-v8`, a campaign runs only the scoped files' fuzz files (see above).

Tests run in a copy of the unit's tracked and untracked files, with the installed `node_modules`. A
test that needs an ignored file or the `.git` directory fails there and is reported as already
failing.

- **Seeds.** Each round is a new vitest process with a new `ASSURE_SEED`. Without the
  [setup file](#seeding-fast-check-from-assure_seed) the inputs are still random, but the reproduce
  command draws different ones, and the finding says so.
- **Rounds.** fast-check's run count is set only in project code, so every round tries the same number
  of inputs, 100 by default. fast-check prints no count for a pass, so a campaign reports rounds
  only.
- **Time limits.** Vitest's test and hook timeouts are off unless a test sets its own. An input that
  makes the code loop forever is not reported: its round is stopped when the target's share ends, and
  so is one still shrinking.

A crasher names the failing test and its counterexample. To turn it into a regression test, write a
test under a new name that calls the code with those values and makes the property's assertion. You
can add the counterexample to the property's `examples` as well, but
[fail-on-base](#fail-on-base-ver-fail-on-base) does not check that entry.

## Mutation (`VER-MUTATION-CHANGED`)

Stryker, with the vitest runner, mutates only the lines changed since `--changed-from` in tracked
source files. The score is `(Killed + Timeout) / (Killed + Timeout + Survived + NoCoverage)`, against
the level's threshold; `CompileError` and `RuntimeError` mutants do not count.

A `// Stryker disable` comment does not remove a mutant from the score: the adapter reports the
mutant Stryker marks `Ignored` as `Survived`. To accept an equivalent mutant, add a waiver to
`waivers.yaml` beside the manifest (`.assure/waivers.yaml` for an `assurance.yaml` in the repository).

`git add` a new file to have it mutated locally; untracked files are skipped.

## Fail-on-base (`VER-FAIL-ON-BASE`)

For a change with a commit whose subject is typed `fix` (`fix:` or `fix(<scope>):`), the adapter
extracts the repository at the base commit, copies in the change's test files, and runs the tests
whose name is new: a test is selected when its file and full name (describe blocks included) do
not exist at the base. Each must fail there. Follow the fail-first loop in `assure-testing`, with
these TypeScript rules:

- Give the regression test a new name. An edited test keeps its old name and is not selected.
- Reproduce the bug through the exports that existed at the base. A test that imports something the
  fix added fails to load there, and counts as an error, not as a failure.
- Pair every fix with a reproducing test under a new name. A fix that selects no test passes with a
  note, unless the manifest sets `require_fix_test: true`.
