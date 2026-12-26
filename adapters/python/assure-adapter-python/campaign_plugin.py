"""The pytest plugin assure-adapter-python loads for `assure fuzz`.

It limits a run to Hypothesis properties, applies the round's seed and example count, and appends one
JSON object per event to ASSURE_CAMPAIGN_LOG. Each event is written as it happens, because a round can
be killed at any moment, and by the process that saw it, because pytest-xdist splits a run.
"""

import json
import os

import pytest

LOG = os.environ["ASSURE_CAMPAIGN_LOG"]
ROUND_SEED = os.environ.get("ASSURE_CAMPAIGN_SEED")
EXAMPLES = os.environ.get("ASSURE_CAMPAIGN_EXAMPLES")
REPLAY = os.environ.get("ASSURE_CAMPAIGN_REPLAY")
SEED_ATTRIBUTE = "_hypothesis_internal_use_seed"


def emit(**event):
    with open(LOG, "a", encoding="utf-8") as f:
        f.write(json.dumps(event) + "\n")


@pytest.hookimpl(tryfirst=True)
def pytest_configure(config):
    from hypothesis import HealthCheck, Phase, settings

    changes = {
        "deadline": None,
        "suppress_health_check": list(HealthCheck),
        # Its explanation names files in the copy, which is gone when the user reads the finding.
        "phases": tuple(p for p in Phase if p is not Phase.explain),
    }
    if EXAMPLES:
        changes["max_examples"] = int(EXAMPLES)
    if REPLAY:
        # Neither new inputs nor more shrinking: only the saved example may fail.
        changes["phases"] = (Phase.reuse,)
    settings.register_profile("assure-campaign", settings.get_profile("default"), **changes)
    if ROUND_SEED:
        # A seed in the project's addopts would repeat one round's inputs in all of them.
        config.option.hypothesis_seed = None


def machine_class(function):
    from hypothesis.stateful import RuleBasedStateMachine

    for cell in getattr(function, "__closure__", None) or ():
        value = cell.cell_contents
        if isinstance(value, type) and issubclass(value, RuleBasedStateMachine):
            return value
    return None


def seed_property(item):
    """Seeds a property as @seed does, except that @seed also turns the example database off."""
    function = getattr(item.obj, "__func__", item.obj)
    machine = machine_class(function)
    if machine is not None:
        setattr(machine, SEED_ATTRIBUTE, int(ROUND_SEED))
        return True
    seeded = False
    # A decorator above @given copies the attribute to its wrapper, but Hypothesis reads its own.
    while function is not None:
        if hasattr(function, SEED_ATTRIBUTE):
            setattr(function, SEED_ATTRIBUTE, int(ROUND_SEED))
            seeded = True
        function = getattr(function, "__wrapped__", None)
    return seeded


def check_seed_attribute():
    import hypothesis
    from hypothesis import given, strategies

    if not hasattr(given(strategies.none())(lambda _: None), SEED_ATTRIBUTE):
        raise pytest.UsageError(
            f"Hypothesis {hypothesis.__version__} has no {SEED_ATTRIBUTE}, "
            "so assure-adapter-python cannot seed its rounds"
        )


@pytest.hookimpl(trylast=True)
def pytest_collection_modifyitems(config, items):
    from hypothesis import is_hypothesis_test

    keep, drop = [], []
    for item in items:
        found = isinstance(item, pytest.Function) and is_hypothesis_test(item.obj)
        (keep if found else drop).append(item)
    if drop:
        config.hook.pytest_deselected(items=drop)
        items[:] = keep
    if ROUND_SEED and keep:
        check_seed_attribute()
    for item in keep:
        if ROUND_SEED and not seed_property(item):
            raise pytest.UsageError(f"assure-adapter-python cannot seed {item.nodeid}")
        if config.pluginmanager.hasplugin("timeout"):
            # The adapter keeps the time; a limit meant for 100 examples would stop a longer round.
            item.add_marker(pytest.mark.timeout(0), append=False)
        name = item.nodeid.split("::", 1)[1]
        emit(event="collected", id=item.nodeid, file=str(item.path), name=name.split("[", 1)[0], select=name)


def pytest_collectreport(report):
    if report.failed:
        emit(event="broken", file=report.nodeid.split("::", 1)[0], text=str(report.longrepr))


@pytest.hookimpl(tryfirst=True)
def pytest_runtest_call(item):
    emit(event="started", id=item.nodeid)


@pytest.hookimpl(wrapper=True, tryfirst=True)
def pytest_runtest_makereport(item):
    report = yield
    if report.when == "call" or not report.passed:
        emit(
            event="result",
            id=item.nodeid,
            when=report.when,
            outcome=report.outcome,
            text=report.longreprtext if report.failed else "",
            statistics=getattr(item, "hypothesis_statistics", ""),
        )
    return report
