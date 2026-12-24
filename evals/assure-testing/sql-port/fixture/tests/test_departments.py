import pytest

from departments import Rules, department_totals, department_totals_sql

RULES = Rules(
    departments=frozenset({"Design", "Sales"}),
    codes=(("4024", "Design"), ("5100", "Sales")),
)
LINES = [("Design (4024)", 100.0), ("Sales", 250.5), ("Studio (5100)", 20.0)]


def test_python_totals():
    assert department_totals(LINES, RULES) == {"Design": 100.0, "Sales": 270.5}


def test_sql_matches_python():
    assert department_totals_sql(LINES, RULES) == pytest.approx(department_totals(LINES, RULES))
