# Kept outside fixture/: proves each seeded bug is catchable (tasks.md group 3 done condition).
from hypothesis import given
from hypothesis import strategies as st

from departments import Rules, department_totals, department_totals_sql

# "Design (4024)" is a rule name as well as "Design", so rules 2 and 3 can both apply.
names = ["Design", "Sales", "Ops", "Design (4024)"]
codes = ["4024", "5100", "77"]
# What GL exports contain: blanks, stray whitespace of every ASCII kind, unknown names, codes the
# rules don't know.
raw = st.sampled_from(
    [None, "", "   ", "Design", " Sales ", "\fOps\v", "Mystery", " Mystery ", "Design (4024)",
     "Studio (4024) ", "Studio (5100)", "Lab (77)", "Lab (9999)"]
)
rules = st.builds(
    Rules,
    departments=st.frozensets(st.sampled_from(names)),
    codes=st.lists(st.tuples(st.sampled_from(codes), st.sampled_from(names)), max_size=5).map(tuple),
)
lines = st.lists(st.tuples(raw, st.integers(-10**6, 10**6).map(lambda c: c / 100)), max_size=10)


@given(lines, rules)
def test_sql_totals_match_python_to_the_cent(ls, r):
    py, sql = department_totals(ls, r), department_totals_sql(ls, r)
    assert set(sql) == set(py)
    for k in py:
        # Both round to cents; summation order can still move a half-cent case by 1 cent.
        assert abs(sql[k] - py[k]) <= 0.01 + 1e-9, k
