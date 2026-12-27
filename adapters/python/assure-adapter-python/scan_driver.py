"""The script assure-adapter-python runs to scan one sensitivity declaration for `assure fuzz`.

Usage: scan_driver.py <declaration> <result file>. ASSURE_SCAN_BASE_ONLY limits it to one run of each
base point. ASSURE_SCAN_COVERAGE names a coverage configuration, and makes it record the lines that run.
"""

import copy
import decimal
import importlib
import json
import os
import sys

NUMBERS = (int, float, decimal.Decimal)


def is_number(value):
    return isinstance(value, NUMBERS) and not isinstance(value, bool)


def text(error):
    try:
        message = str(error)
    except Exception:
        message = ""
    name = type(error).__name__
    return f"{name}: {message}" if message else name


def load(path):
    # As pytest imports a test file: from the directory above its outermost package.
    directory, file = os.path.split(os.path.abspath(path))
    name = file[: -len(".py")]
    while os.path.exists(os.path.join(directory, "__init__.py")):
        directory, package = os.path.split(directory)
        name = f"{package}.{name}"
    if getattr(sys.flags, "safe_path", False):
        sys.path.insert(0, directory)
    else:
        sys.path[0] = directory  # It was this script's own.
    return importlib.import_module(name)


def stepped(value, step):
    # The project may have lowered the precision, which would round the step away.
    with decimal.localcontext() as context:
        context.prec = 10_000
        return value + step, value - step


def malformed(points, steps, run):
    if not isinstance(points, dict):
        return "it has no dict named POINTS"
    if not isinstance(steps, dict):
        return "it has no dict named STEPS"
    if not callable(run):
        return "it has no function named run"
    for name, step in steps.items():
        if not isinstance(name, str):
            return f"the input {name!r} in STEPS is not a string"
        if not is_number(step):
            return f'the step for "{name}" is a {type(step).__name__}, not an int, a float, or a Decimal'
    for name, point in points.items():
        if not isinstance(name, str):
            return f"the base point {name!r} is not named by a string"
        if not isinstance(point, dict):
            return f'the base point "{name}" is not a dict'
        for key, step in steps.items():
            if key not in point:
                continue
            given = f'the base point "{name}" gives "{key}" as a {type(point[key]).__name__}'
            if isinstance(point[key], bool):
                return given + ", which has no steps"
            try:
                stepped(point[key], step)
            except Exception:
                return f"{given}, which its step, a {type(step).__name__}, cannot be added to"
    return ""


def attempt(run, point, changes):
    try:
        outputs = run({**copy.deepcopy(point), **changes})
        if not isinstance(outputs, dict):
            return {"error": f"run returned a {type(outputs).__name__}, not a dict of outputs"}
        for name in outputs:
            if not isinstance(name, str):
                return {"error": f"run returned the output {name!r}, which is not named by a string"}
        return {"outputs": {name: str(value) for name, value in outputs.items()}}
    except KeyboardInterrupt:
        raise
    except BaseException as e:  # sys.exit and pytest.skip do not raise an Exception.
        return {"error": text(e)}


def scan(points, steps, run, base_only):
    """Yields the result of each run, in the order ReadScan expects."""
    for point in points.values():
        first = attempt(run, point, {})
        yield first
        if "error" in first:
            return
        if base_only:
            continue
        for name, step in steps.items():
            for value in stepped(point[name], step):
                yield attempt(run, point, {name: value})
        yield attempt(run, point, {})


def main(path, results):
    base_only = bool(os.environ.get("ASSURE_SCAN_BASE_ONLY"))
    config = os.environ.get("ASSURE_SCAN_COVERAGE")
    with open(results, "a", encoding="utf-8", errors="backslashreplace") as out:

        def emit(line):
            out.write(json.dumps(line, ensure_ascii=False) + "\n")
            out.flush()

        try:
            declaration = load(path)
        except (Exception, SystemExit) as e:
            emit({"error": "it does not load: " + text(e)})
            return
        points, steps, run = (getattr(declaration, name, None) for name in ("POINTS", "STEPS", "run"))
        problem = malformed(points, steps, run)
        if problem:
            emit({"malformed": problem})
            return
        emit(
            {
                "points": [{"name": name, "inputs": [k for k in p if isinstance(k, str)]} for name, p in points.items()],
                "steps": [{"input": name, "step": str(step)} for name, step in steps.items()],
            }
        )
        if any(name not in point for point in points.values() for name in steps):
            return  # The reader finds this in the header, and calls the declaration malformed.
        recorder = None
        if config:
            import coverage

            # Started after the declaration has loaded, because lines run by an import do not count.
            recorder = coverage.Coverage(config_file=config)
            recorder.start()
        try:
            for line in scan(points, steps, run, base_only):
                emit(line)
        finally:
            if recorder:
                recorder.stop()
                recorder.save()


if __name__ == "__main__":
    main(sys.argv[1], sys.argv[2])
