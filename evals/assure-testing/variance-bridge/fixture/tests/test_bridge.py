import pytest

from bridge import Cohort, bridge


def test_more_subscribers_at_plan_price_is_all_volume():
    b = bridge([Cohort("ios", 100, 4.99, 120, 4.99)])["ios"]
    assert b.volume == pytest.approx(99.80)
    assert b.price == 0
    assert b.interaction == 0
    assert b.total == pytest.approx(99.80)


def test_platforms_are_bridged_separately():
    result = bridge([Cohort("ios", 10, 9.99, 10, 9.99), Cohort("web", 5, 9.99, 4, 9.99)])
    assert set(result) == {"ios", "web"}
    assert result["web"].total == pytest.approx(-9.99)
