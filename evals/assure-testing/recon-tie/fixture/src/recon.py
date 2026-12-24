"""Bank statement to cash ledger tie-out for one account-month, and drift since finalizing."""

from collections import Counter
from dataclasses import dataclass
from decimal import Decimal

TIE_TOL = Decimal("0.005")
"""Two amounts tie when they differ by less than half a cent."""


@dataclass(frozen=True)
class StmtLine:
    date: str
    description: str
    amount: float
    """Signed: positive is money into the account."""


@dataclass(frozen=True)
class LedgerRow:
    id: int
    date: str
    amount: float
    """Unsigned; `side` gives the direction."""
    side: str
    """"debit" is money into the account, "credit" is money out."""


@dataclass(frozen=True)
class Exception_:
    date: str
    amount: float
    kind: str
    """"MISSING IN LEDGER" or "MISSING ON STATEMENT"."""


@dataclass(frozen=True)
class TieOut:
    matched: list[tuple[StmtLine, LedgerRow]]
    exceptions: list[Exception_]


def signed(row: LedgerRow) -> float:
    """The row's amount as the bank sees it: positive for money in."""
    return row.amount if row.side == "debit" else -row.amount


def tie_out(stmt: list[StmtLine], ledger: list[LedgerRow]) -> TieOut:
    """Match statement lines to ledger rows by signed amount, within TIE_TOL.

    Each ledger row matches at most one statement line. Same-date matches are made first, then
    amount-only matches. Every unmatched line and row becomes an exception.

    The exceptions depend on which lines and rows there are, not on their order: matching is
    greedy, so both sides are put in one canonical order first.
    """
    available = sorted(ledger, key=lambda r: (r.date, signed(r), r.id))
    matched: list[tuple[StmtLine, LedgerRow]] = []
    pending: list[StmtLine] = []
    for s in sorted(stmt, key=lambda s: (s.date, s.amount, s.description)):
        row = _take(available, s, same_date=True)
        if row is None:
            pending.append(s)
        else:
            matched.append((s, row))

    exceptions: list[Exception_] = []
    for s in pending:
        row = _take(available, s, same_date=False)
        if row is None:
            exceptions.append(Exception_(s.date, round(s.amount, 2), "MISSING IN LEDGER"))
        else:
            matched.append((s, row))
    for r in available:
        exceptions.append(Exception_(r.date, round(signed(r), 2), "MISSING ON STATEMENT"))
    return TieOut(matched, exceptions)


def _take(available: list[LedgerRow], s: StmtLine, same_date: bool) -> LedgerRow | None:
    """Remove and return the first available row that ties to `s`, or None."""
    for i, r in enumerate(available):
        if _ties(signed(r), s.amount) and (not same_date or r.date == s.date):
            return available.pop(i)
    return None


def _ties(a: float, b: float) -> bool:
    # Compared as the decimals they were written as: in floats, 100.005 - 100.0 is 0.00499...,
    # so amounts exactly half a cent apart would tie. float() first: a float subclass such as
    # numpy.float64 reprs as "np.float64(...)", which Decimal rejects.
    return abs(Decimal(repr(float(a))) - Decimal(repr(float(b)))) < TIE_TOL


def drift(finalized: TieOut, current: TieOut) -> dict[str, list[Exception_]]:
    """Exceptions that appeared ("new") or went away ("cleared") since the tie-out was finalized.

    Two exceptions with the same date, amount, and kind are two exceptions: a second
    identical bank charge is new drift.
    """

    def key(e: Exception_) -> tuple[str, float, str]:
        return (e.date, e.amount, e.kind)

    before, after = Counter(finalized.exceptions), Counter(current.exceptions)
    return {
        "new": sorted((after - before).elements(), key=key),
        "cleared": sorted((before - after).elements(), key=key),
    }
