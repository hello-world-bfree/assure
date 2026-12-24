from recon import LedgerRow, StmtLine, drift, tie_out


def test_statement_line_without_ledger_row_is_an_exception():
    result = tie_out([StmtLine("2026-11-03", "STRIPE PAYOUT", 120.00)], [])
    assert [e.kind for e in result.exceptions] == ["MISSING IN LEDGER"]
    assert result.matched == []


def test_ledger_row_without_statement_line_is_an_exception():
    result = tie_out([], [LedgerRow(1, "2026-11-04", 45.10, "credit")])
    assert [e.kind for e in result.exceptions] == ["MISSING ON STATEMENT"]


def test_drift_reports_a_new_exception():
    finalized = tie_out([], [])
    current = tie_out([StmtLine("2026-11-03", "WIRE FEE", -15.00)], [])
    assert len(drift(finalized, current)["new"]) == 1
    assert drift(finalized, current)["cleared"] == []
