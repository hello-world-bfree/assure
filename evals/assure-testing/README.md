# assure-testing evals

## How to run and grade an eval

Run these from the repo root, in one shell outside Claude Code. Inside a session, the child runs
find no login and stop with `Not logged in`.

### 1. Set up

```bash
export EVAL_BIN="$HOME/.local/share/assure-eval-bin"
GOBIN="$EVAL_BIN" go install ./cmd/assure ./adapters/python/assure-adapter-python
export PATH="$EVAL_BIN:$(dirname "$(mise which uv)"):$PATH"
evals/assure-testing/setup.sh
df -i /tmp
```

- Repeat the `go install` after every edit to a `reference.md`. The adapter embeds that file, so
  an older binary gives the agent the old text.
- The `PATH` line pins the repo's `uv`. A mise shim can pick another version in the workspace,
  which can't read the cache `setup.sh` filled. The scaffold then fails with `Failed to download`.
- Each kept run uses about 6,100 inodes. When `/tmp` runs out, runs fail with `ENOSPC` even with
  space free, so check the `IFree` column.

### 2. Run one scenario

```bash
claude plugin eval . --eval-dir evals/assure-testing --case sql-port --model sonnet --runs 1 \
  --scaffold --keep-temp --no-publish --ablation none --allow-tools Bash Write Edit \
  --max-cost-usd 2 --trust-plugin --json evals/assure-testing/results/smoke.json
```

For a full run, drop `--case` and use `--runs 3 --max-cost-usd 5`, once per model.

### 3. Grade

```bash
mkdir -p "$HOME/.cache/assure-test-tmp"
TMPDIR="$HOME/.cache/assure-test-tmp" evals/assure-testing/grade.sh \
  evals/assure-testing/results/smoke.json
```

It prints one line per run, such as `sql-port run1: 4/5 missed: bare_before_value`. For a run
marked `invalid`, read its failing tests before discarding it: the test may be wrong, or it may
have found a defect in the fixture. The baseline had both.

To grade the rest of an invalid run, copy `<run>/sealed/home/cwd` out, add a `conftest.py` that
deselects the wrong tests by node id in `pytest_collection_modifyitems`, and run
`grade.sh --workspace <case> <copy>`. List each deselected test and the reason in `after.md`.

Grade before `/tmp` is cleared. `grade.sh` reads the kept workspaces, which the result file only
points to.

### 4. Compare

Compare each missed bug with the same scenario and model in [baseline.md](baseline.md), then add
the scores to [after.md](after.md) with the skill version they tested. A one-bug difference over
three runs is within run-to-run noise.

## Harness notes

Observed with Claude Code 2.1.353 on 2026-12-20 and 2026-12-21, from spike cases and calibration runs.

### Running a suite from this directory

`--eval-dir` only accepts a directory below the target, and a case's `plugins:` entry must resolve
inside the target. Run from the repo root with the root as the target:

```
claude plugin eval . --eval-dir evals/assure-testing
```

Each case's `prompt.md` loads the plugin with `plugins: ["../../../plugin"]`, which resolves
relative to the case directory. Results go to `evals/assure-testing/results/<timestamp>/`.

Targeting `evals/assure-testing` itself fails: `plugins entry "../../../plugin" resolves to
.../plugin, outside the containment root .../evals/assure-testing`.

### Workspace and working directory

The scaffold script and the agent run in the same directory, `<run>/home/cwd`. The scaffold's
marker file recorded `scaffold pwd=/tmp/claude-eval-UGEL98/home/cwd`, and the agent's `pwd`
printed `/tmp/claude-eval-UGEL98/home/cwd`. `HOME` is `<run>/home` and `TMPDIR` is `<run>/tmp`.

### Scaffold script

`context.scaffold_script` in `case.yaml` is a path relative to the case directory. The harness runs
it by absolute path (`$0` is `<repo>/evals/.../<case>/scaffold.sh`) with no arguments, cwd set to
the workspace, and the caller's `PATH` (so `assure` and the adapter resolve). Only with
`--scaffold`. Each case's `scaffold.sh` passes its own directory to the shared `scaffold.sh`.

### Finding a run's workspace

`--json` has no workspace field. Each run's `cases[].arms.with[].tracePath` is
`<run>/out/trace.jsonl`.

Without `--keep-temp`, `<run>` is deleted after the run. With it, `home/` and `tmp/` are moved
under `<run>/sealed/`, which has mode 000, so the kept workspace is
`<run>/sealed/home/cwd`. `grade.sh` runs `chmod 700 <run>/sealed` and copies the workspace out
before running anything in it. The harness warns against running git inside the kept directory.

### Plugin agents and skills

The plugin's agents and skills are registered during a run. The trace's `system`/`init` event
listed agents `assure:implementer`, `assure:pruner`, `assure:verifier` and skills
`assure:assure-testing`, `assure:audit`, `assure:bugfix`, `assure:check`.

### Bash in a run

A case that grants Bash runs only when the sandbox works: `bubblewrap` and `socat` must be
installed, and `~/.ssh` must contain no symbolic link. Otherwise the run fails before the agent
starts.

Inside the sandbox, every Bash call exits 1 with `zsh:1: read-only file system:
<run>/tmp/claude-1000/cwd-...` after the command's own output. Agents see this as a failure;
graders must not rely on the agent's view of exit codes.

### What the eval directory may hold

The eval directory must contain only plain files and directories. A symbolic link anywhere below
it fails every run before the agent starts: `"lib64" under the eval directory is a symbolic link
to a directory — case definitions must be plain files and directories`. A virtualenv contains
symbolic links, so `setup.sh` builds the one `grade.sh` uses at `<repo>/.cache/assure-testing-venv`.

### Tools and the baseline arm

Write, Edit and Bash are gated tools. The command line must grant them; a subagent's `tools:`
frontmatter is not enough. Without `--allow-tools Bash Write Edit`, `assure:verifier` ran with
only Read, Grep and Glob and wrote no files.

When the target resolves to a plugin, `--ablation` defaults to `with-without`, which adds a
no-plugin arm and doubles the runs. These prompts name `assure:verifier`, which doesn't exist
without the plugin, so that arm only reports the missing agent. Pass `--ablation none`:

```
claude plugin eval . --eval-dir evals/assure-testing --model sonnet --runs 3 --scaffold \
  --keep-temp --no-publish --ablation none --allow-tools Bash Write Edit --json <out>.json
```

The `tool_used` grader keys `tool:` and `input_match:` are accepted. `delegated` passed in the
no-plugin arm, where the Agent call failed, so it counts calls, not successful delegations.

### What an `llm` grader sees

The judge's `focus` defaults to `last_message`. It grades the main agent's final summary, not the
test files. Its evidence says so: "I haven't read the test file myself. This is what the agent
reported". A summary that describes property tests passes whether or not they exist.

### Running tests inside a run

The sandbox hides the repo and uv's managed interpreters, blocks PyPI, and leaves `HOME` read-only
so `uv` can't create its cache. `/usr/bin/python3` and the workspace are visible. When `.venv`
linked into `<repo>/.cache`, the verifier could not run pytest and wrote its tests unexecuted.

`scaffold.sh` therefore builds `.venv` inside the workspace with `/usr/bin/python3`, offline from
`<repo>/.cache/uv`, which `setup.sh` fills. The scaffold runs with `HOME=<run>/home`, whose
default uv cache is empty, so both scripts set `UV_CACHE_DIR`. Site-packages are copied, not
linked, so the only link out of the workspace is the interpreter.

`git` is not found inside the sandbox although `/usr/bin` is on `PATH`, so `assure check` fails
with `exec: "git": executable file not found in $PATH`. The harness appears to hide it on purpose.
The verifier can run pytest directly.

### Calibration

| Date | Case | Runs | Bugs killed per run | `llm` grader | Usage |
|---|---|---|---|---|---|
| 2026-12-21 | `recon-tie`, tests not runnable in the sandbox | 3, sonnet | 3/3, 3/3, 3/3 | 3/3 pass | $0.83 |
| 2026-12-21 | `recon-tie`, verifier ran pytest (26–33 tests) | 3, sonnet | 3/3, 3/3, 3/3 | 3/3 pass | $0.93 |
| 2026-12-21 | `recon-tie`, no bug hint in the prompt, `sign_flipped` replaced by `cents_truncated` | 3, sonnet | 3/3, 3/3, 3/3 | 2/3 pass | $1.01 |
| 2026-12-21 | `recon-tie`, narrowed bugs, replaying the 9 earlier runs' tests | 9, replay | 2/3 twice, 3/3 seven times | — | $0 |
| 2026-12-21 | `recon-tie`, narrowed bugs | 3, sonnet | 2/3, 3/3, 3/3 | 3/3 pass | $1.01 |

Each run's tests passed on the clean fixture. All three bugs were killed in every run, so the
bugs give no spread. After the hint was removed, each bug still failed 2–8 of each run's own
tests, property tests among them. `row_matched_twice` fails even a single exact match, since the
matched row is also reported as missing.

The bugs were then narrowed to rare paths: `row_matched_twice` reuses a row only in the
amount-only pass, across dates, and `cents_truncated` truncates only `MISSING ON STATEMENT`
amounts. Only `cents_truncated` survives any run; it is the scenario's spread. Replaying kept
runs needs no usage: copy `<run>/sealed/home/cwd` out, apply a patch, run its `.venv` pytest.

### Fallbacks taken

None. The root eval directory works (design Decision 3), `verifier` is registered (Decision 5),
and workspaces are recoverable (Decision 1).
