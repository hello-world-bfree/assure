---
name: bugfix
description: Fix a bug fail-first — a verifier reproduces it with a failing test, an implementer fixes it.
argument-hint: <issue | finding id | failing seed>
disable-model-invocation: true
---

# Bug fix

Input: `$ARGUMENTS`, one of:

- an issue reference;
- a finding id, 16 hex digits with an optional `-<n>`, from the findings file `assure fuzz` names on
  its last line: `.assure/state/fuzz/findings.json` under a manifest in the repository, or
  `assure/state/fuzz/findings.json` under the git directory for a user-level manifest;
- a failing seed: an input that makes the code fail.

1. **Understand the bug.** For an issue, read it with `gh issue view <issue>`. For a finding id, read
   the finding and run its `reproduce` command from the directory the manifest governs (the
   repository root for a user-level manifest). If the id is not in the file, a later campaign
   replaced it: ask the human for the input. If the command passes, use the counterexample in
   `detail`. For a seed, run the code on it and capture the failure. State the expected and the
   actual behavior.
2. **Reproduce it red.** Delegate to `assure:verifier`: give it the expected and actual
   behavior and the input, and ask for a test that fails on the current code for that reason. For a
   finding, give it the `target`, `detail`, and `input_file` too, and ask for the counterexample as a
   regression test in the form `assure reference <language>` gives under "Campaigns". A seed goes
   into the fuzz corpus as well. The verifier must not change source.
3. **Confirm red.** Run the new test on the unfixed code. It must fail, and the failure must be the
   bug, not a compile error. If it passes, return to step 2 with what you observed.
4. **Fix.** Delegate to `assure:implementer`: give it the bug and the failing test's
   name, and ask for the smallest source change that makes the test pass. The implementer must not
   change tests.
5. **Confirm green.** Run `assure check --fast`. Every objective passes, including the new test.
6. **Hand off.** Report the test, the fix, and the check result. Tell the human to commit with a
   subject typed `fix` (`fix:` or `fix(<scope>):`), so `VER-FAIL-ON-BASE` checks that the test
   fails on the base commit. Leave the commit to the human.
