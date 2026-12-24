#!/usr/bin/env bash
# Builds the shared fixture virtualenv once and checks what eval runs need from the host.
# The venv lives outside the eval dir, which claude plugin eval rejects if it holds any symlink
# (a venv has several). grade.sh runs tests with it. Scaffold scripts build their own venv from
# the uv cache this sync fills, with the same interpreter, so they need no network.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
env_dir=$here/env
venv=$(cd "$here/../.." && pwd)/.cache/assure-testing-venv
fail=0

need() {
  if ! command -v "$1" >/dev/null 2>&1; then
    echo "setup: $1 is not on PATH. $2" >&2
    fail=1
  fi
}

need uv "Install uv (mise use -g uv)."
need assure "Run: go install ./... from the repo root."
need assure-adapter-python "Run: go install ./... from the repo root."
# Without these, claude plugin eval refuses every case that grants Bash.
need bwrap "Install bubblewrap."
need socat "Install socat."
[ "$fail" = 0 ] || exit 1

# A symlink inside ~/.ssh also makes the eval sandbox refuse Bash cases.
if [ -n "$(find "$HOME/.ssh" -mindepth 1 -type l -print -quit 2>/dev/null)" ]; then
  echo "setup: ~/.ssh contains a symbolic link; claude plugin eval refuses Bash cases until it is replaced or moved out." >&2
  exit 1
fi

# --locked fails instead of rewriting uv.lock, so every run tests against the committed versions.
# The harness gives the scaffold a fresh HOME, so it reads this cache by explicit path.
# --reinstall fills the cache even when the venv is already in sync.
UV_CACHE_DIR=$(dirname "$venv")/uv UV_PYTHON=/usr/bin/python3 UV_PROJECT_ENVIRONMENT=$venv uv sync --locked --reinstall --project "$env_dir" --quiet

echo "setup: ready ($venv)"
