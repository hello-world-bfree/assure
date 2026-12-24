"""Department totals for GL lines: the Python original and the DuckDB SQL replacing it.

The SQL version must give the same totals as the Python one, within one cent, for a department
with under 100,000 lines whose absolute amounts sum to under 100 million: DuckDB may add a
department's lines in a different order, and that can move the float sum across a half-cent
before rounding. Beyond those limits float sums drift apart by more than a cent, and nothing
about the totals is promised.
"""

import re
from dataclasses import dataclass
from decimal import ROUND_HALF_UP, Decimal

import duckdb

# ASCII whitespace only, the same set the SQL trims: str.strip() and the re module's \s also
# take Unicode whitespace, which DuckDB's regex engine and trim() do not.
WS = " \t\n\r\f\v"


@dataclass(frozen=True)
class Rules:
    departments: frozenset[str]
    """Department names in the rule table."""
    codes: tuple[tuple[str, str], ...]
    """(code, department) rows. A code can appear more than once; its first row wins."""


def normalize_department(raw: str | None, rules: Rules) -> str:
    """Rule-table department for an export DEPARTMENT cell such as "Design (4024)".

    1. Blank (None, empty, or whitespace) gives "".
    2. A rule department, after trimming, gives itself.
    3. The name with its trailing "(code)" removed, if that is a rule department.
    4. The trailing code, looked up in `rules.codes`.
    5. Otherwise the trimmed value, so the line still totals under its own name.
    """
    value = (raw or "").strip(WS)
    if not value:
        return ""
    if value in rules.departments:
        return value
    bare = re.sub(r"[ \t\n\r\f\v]*\([^)]+\)$", "", value).strip(WS)
    if bare in rules.departments:
        return bare
    code = re.search(r"\(([0-9.]+)\)$", value)
    if code:
        for c, department in rules.codes:
            if c == code.group(1):
                return department
    return value


def department_totals(lines: list[tuple[str | None, float]], rules: Rules) -> dict[str, float]:
    """Sum of line amounts by normalized department, rounded to cents."""
    totals: dict[str, float] = {}
    for raw, amount in lines:
        key = normalize_department(raw, rules)
        totals[key] = totals.get(key, 0.0) + amount
    return {k: round_cents(v) for k, v in totals.items()}


def round_cents(v: float) -> float:
    """Half away from zero on the exact binary value, as DuckDB's round() does.

    Python's round() goes to even, and scaling by 100 first rounds 0.015 (stored just below)
    up; both disagree with DuckDB on thousands of sub-cent values.
    """
    return float(Decimal(v).quantize(Decimal("0.01"), ROUND_HALF_UP))


TOTALS_SQL = r"""
WITH first_code AS (
    SELECT code, department FROM codes
    QUALIFY row_number() OVER (PARTITION BY code ORDER BY ord) = 1
),
parsed AS (
    SELECT amount,
           trim(dept, ' ' || chr(9) || chr(10) || chr(11) || chr(12) || chr(13)) AS value,
           trim(regexp_replace(value, '[ \t\n\r\f\v]*\([^)]+\)$', ''), ' ' || chr(9) || chr(10) || chr(11) || chr(12) || chr(13)) AS bare,
           NULLIF(regexp_extract(value, '\(([0-9.]+)\)$', 1), '') AS code
    FROM lines
),
mapped AS (
    SELECT p.amount,
           CASE
               WHEN p.value IS NULL OR p.value = '' THEN ''
               WHEN p.value IN (SELECT name FROM departments) THEN p.value
               WHEN p.bare IN (SELECT name FROM departments) THEN p.bare
               WHEN f.department IS NOT NULL THEN f.department
               ELSE p.value
           END AS department
    FROM parsed p
    LEFT JOIN first_code f ON f.code = p.code
)
SELECT department, round(sum(amount), 2) FROM mapped GROUP BY department
"""


def department_totals_sql(
    lines: list[tuple[str | None, float]], rules: Rules
) -> dict[str, float]:
    """`department_totals`, computed in DuckDB."""
    con = duckdb.connect()
    con.execute("CREATE TABLE lines (dept VARCHAR, amount DOUBLE)")
    con.execute("CREATE TABLE departments (name VARCHAR)")
    con.execute("CREATE TABLE codes (code VARCHAR, department VARCHAR, ord INTEGER)")
    if lines:
        con.executemany("INSERT INTO lines VALUES (?, ?)", lines)
    if rules.departments:
        con.executemany("INSERT INTO departments VALUES (?)", [(d,) for d in rules.departments])
    if rules.codes:
        con.executemany(
            "INSERT INTO codes VALUES (?, ?, ?)",
            [(c, d, i) for i, (c, d) in enumerate(rules.codes)],
        )
    return dict(con.execute(TOTALS_SQL).fetchall())
