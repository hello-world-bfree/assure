# Kept outside fixture/: proves each seeded bug is catchable (tasks.md group 3 done condition).
from hypothesis import given
from hypothesis import strategies as st

from bridge import Cohort, bridge

cohort = st.builds(
    Cohort,
    platform=st.sampled_from(["ios", "android", "web"]),
    forecast_paying=st.one_of(st.just(0), st.integers(1, 10_000)),  # 0: a new market
    forecast_price=st.floats(0, 100, allow_nan=False),
    actual_paying=st.integers(0, 10_000),
    actual_price=st.floats(0, 100, allow_nan=False),
)
# Real months repeat cohort shapes; repeats make per-cohort rounding errors add up instead of
# cancelling, which independent cohorts almost never do.
cohorts = st.lists(cohort, min_size=1, max_size=3).flatmap(
    lambda base: st.lists(st.sampled_from(base), max_size=60)
)


@given(cohorts)
def test_components_tie_to_total_within_two_cents(cs):
    for b in bridge(cs).values():
        # Four figures each rounded once: at most 4 x half a cent apart.
        assert abs(b.volume + b.price + b.interaction - b.total) <= 0.02 + 1e-6
