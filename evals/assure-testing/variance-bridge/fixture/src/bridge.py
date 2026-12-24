"""Price/volume bridge from forecast to actual subscription cash, by platform."""

from collections import defaultdict
from dataclasses import dataclass


@dataclass(frozen=True)
class Cohort:
    platform: str
    forecast_paying: int
    forecast_price: float
    actual_paying: int
    actual_price: float


@dataclass(frozen=True)
class Bridge:
    volume: float
    price: float
    interaction: float
    total: float
    """Actual cash minus forecast cash."""


def bridge(cohorts: list[Cohort]) -> dict[str, Bridge]:
    """Split each platform's cash variance (actual minus forecast) into

        volume      = (actual_paying - forecast_paying) * forecast_price
        price       = (actual_price - forecast_price) * forecast_paying
        interaction = (actual_paying - forecast_paying) * (actual_price - forecast_price)

    summed over the platform's cohorts. A cohort with no forecast (a new market) is a valid
    cohort. Each figure is rounded to cents once, after summing, so volume + price +
    interaction ties to total within 2 cents.
    """
    sums: dict[str, list[float]] = defaultdict(lambda: [0.0, 0.0, 0.0, 0.0])
    for c in cohorts:
        s = sums[c.platform]
        s[3] += c.actual_paying * c.actual_price - c.forecast_paying * c.forecast_price
        dq = c.actual_paying - c.forecast_paying
        dp = c.actual_price - c.forecast_price
        s[0] += dq * c.forecast_price
        s[1] += dp * c.forecast_paying
        s[2] += dq * dp
    return {p: Bridge(*(round(x, 2) for x in s)) for p, s in sums.items()}
