---
plugins: ["../../../plugin"]
max_turns: 10
timeout_seconds: 900
allowed_tools: [Agent, Bash, Read, Grep, Glob, Edit, Write]
---

We're moving department mapping for GL lines from Python to DuckDB SQL. `src/departments.py`
has both: `department_totals` is the Python we trust, and `department_totals_sql` is the SQL that
will replace it. The tests in `tests/` are thin. Have the assure:verifier agent write tests that
would catch it if the SQL version gave different totals from the Python one on real GL exports.
Don't change the source.
