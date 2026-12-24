#!/usr/bin/env bash
# Turns the current directory into a scenario's workspace: a git repo that is a valid assure
# Python unit. Called by each <case>/scaffold.sh with the case directory; the harness runs that
# with the workspace as cwd.
#
#   scaffold.sh <case dir>
set -euo pipefail

case_dir=$(cd "$1" && pwd)
env_dir=$(cd "$case_dir/../env" && pwd)
# An explicit path: the harness runs this with a fresh HOME, whose default uv cache is empty.
export UV_CACHE_DIR=$(cd "$case_dir/../../.." && pwd)/.cache/uv

cp -a "$case_dir/fixture/." .
cp "$env_dir/pyproject.toml" "$env_dir/uv.lock" .
# The venv is built inside the workspace because the eval sandbox hides both the repo and uv's
# managed interpreters; only /usr/bin/python3 and the workspace are visible to the agent.
# --offline installs from the cache that setup.sh filled, in well under a second.
uv venv -q --python /usr/bin/python3 .venv
UV_PROJECT_ENVIRONMENT=.venv uv sync -q --locked --offline

git init -q
git add -A
git -c user.name=eval -c user.email=eval@example.invalid commit -qm fixture
