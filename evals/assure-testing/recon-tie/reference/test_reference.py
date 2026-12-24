# Kept outside fixture/: proves each seeded bug is catchable (tasks.md group 3 done condition).
from hypothesis import given
from hypothesis import strategies as st

from recon import LedgerRow, StmtLine, drift, tie_out

dates = st.sampled_from(["2026-11-03", "2026-11-04", "2026-11-05"])
cents = st.integers(-50_000, 50_000).filter(bool).map(lambda c: c / 100)
# Few distinct amounts, so repeated (date, amount) pairs are common.
amounts = st.sampled_from([-15.0, 120.0]) | cents
lines = st.lists(st.builds(StmtLine, dates, st.just("X"), amounts), max_size=8)


def mirror(stmt):
    return [
        LedgerRow(i, s.date, abs(s.amount), "debit" if s.amount > 0 else "credit")
        for i, s in enumerate(stmt)
    ]


@given(lines)
def test_mirrored_ledger_ties_clean(stmt):
    assert tie_out(stmt, mirror(stmt)).exceptions == []


@given(lines, lines)
def test_every_line_and_row_is_accounted_for_once(stmt, other):
    ledger = mirror(other)
    result = tie_out(stmt, ledger)
    kinds = [e.kind for e in result.exceptions]
    assert len(result.matched) + kinds.count("MISSING IN LEDGER") == len(stmt)
    assert len(result.matched) + kinds.count("MISSING ON STATEMENT") == len(ledger)


@given(lines.filter(bool))
def test_repeating_an_unmatched_line_is_new_drift(stmt):
    finalized = tie_out(stmt, [])
    current = tie_out(stmt + [stmt[0]], [])
    assert len(drift(finalized, current)["new"]) == 1


@given(lines)
def test_unmatched_exceptions_carry_each_amount_to_the_cent(stmt):
    # Each side alone: every item is an exception, carrying its own signed amount.
    for result in (tie_out(stmt, []), tie_out([], mirror(stmt))):
        amounts = sorted(e.amount for e in result.exceptions)
        assert len(amounts) == len(stmt)
        for got, want in zip(amounts, sorted(s.amount for s in stmt)):
            assert abs(got - want) < 0.005
