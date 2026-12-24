#!/usr/bin/env bash
# Bug-kill grading over kept eval workspaces.
#
#   grade.sh <result.json>              every run of every case in a `claude plugin eval --json` result
#   grade.sh --workspace <case> <dir>   one workspace, for checking a hand-made one
#
# For each workspace, the agent's tests run on the clean fixture, then on a fresh copy per
# <case>/bugs/*.patch. A bug is killed when pytest reports failing tests (exit 1). A run whose
# tests don't pass on the clean fixture is invalid: its kills would mean nothing.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
python=$(cd "$here/../.." && pwd)/.cache/assure-testing-venv/bin/python
# Where <case>/bugs/ lives; overridden only to check grade.sh against a hand-made case.
cases=${GRADE_CASES:-$here}
work=$(mktemp -d)
trap 'chmod -R u+w "$work" && rm -rf "$work"' EXIT

[ -x "$python" ] || { echo "grade: $python missing; run setup.sh" >&2; exit 2; }

# Fixed seeds and order so a rerun of grade.sh on one workspace gives the same kills.
run_tests() {
  (cd "$1" && timeout 300 "$python" -m pytest -q -x -p no:cacheprovider -p no:randomly \
    --hypothesis-seed=0 >"$1.log" 2>&1)
}

# Prints "<case> <label>: <killed>/<seeded> [missed: ...]" or "<case> <label>: invalid (<why>)".
grade_ws() {
  local case=$1 ws=$2 label=$3
  local bugs=("$cases/$case"/bugs/*.patch)
  if [ ! -e "${bugs[0]}" ]; then
    echo "$case $label: invalid (no bugs in $cases/$case/bugs)"
    return
  fi
  if [ ! -d "$ws" ]; then
    echo "$case $label: invalid (no workspace at $ws; run the eval with --keep-temp)"
    return
  fi

  local clean=$work/$case-$label-clean status=0
  cp -a "$ws" "$clean"
  run_tests "$clean" || status=$?
  if [ "$status" != 0 ]; then
    echo "$case $label: invalid (tests exit $status on the clean fixture: $(tail -n 1 "$clean.log"))"
    return
  fi

  local killed=0 missed=() bug name copy
  for bug in "${bugs[@]}"; do
    name=$(basename "$bug" .patch)
    copy=$work/$case-$label-$name
    cp -a "$ws" "$copy"
    if ! patch -d "$copy" -p1 --quiet --forward <"$bug" >/dev/null; then
      echo "$case $label: invalid ($name.patch does not apply; did the agent edit the fixture?)"
      return
    fi
    status=0
    run_tests "$copy" || status=$?
    case $status in
      1) killed=$((killed + 1)) ;;
      0) missed+=("$name") ;;
      *) missed+=("$name(exit $status)") ;;
    esac
  done

  local line="$case $label: $killed/${#bugs[@]}"
  [ ${#missed[@]} = 0 ] || line+=" missed: ${missed[*]}"
  echo "$line"
}

if [ "${1:-}" = --workspace ]; then
  [ $# = 3 ] || { echo "usage: grade.sh --workspace <case> <dir>" >&2; exit 2; }
  grade_ws "$2" "$(cd "$3" && pwd)" manual
  exit 0
fi

[ $# = 1 ] || { echo "usage: grade.sh <result.json> | --workspace <case> <dir>" >&2; exit 2; }

jq -r '.cases[] | .name as $c | .arms.with | to_entries[] | [$c, (.key + 1 | tostring), (.value.tracePath // "")] | @tsv' "$1" |
  while IFS=$'\t' read -r case n trace; do
    if [ -z "$trace" ]; then
      echo "$case run$n: invalid (no tracePath; the run did not start)"
      continue
    fi
    run=$(dirname "$(dirname "$trace")")
    [ -d "$run/sealed" ] && chmod 700 "$run/sealed"
    grade_ws "$case" "$run/sealed/home/cwd" "run$n"
  done
