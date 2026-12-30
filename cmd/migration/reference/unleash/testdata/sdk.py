"""Loads documents in Yggdrasil, the core of the Python SDK of Unleash, and prints everything it answers.

The input and the output are the ones of sdk.cjs. The first argument is the directory having yggdrasil_engine
(pip install --target <directory> yggdrasil-engine).
"""
import json
import os
import sys

sys.path.insert(0, sys.argv[1])
from yggdrasil_engine.engine import UnleashEngine  # noqa: E402


# The engine writes a long text each time it meets variants without weight, which it does not support.
os.dup2(os.open(os.devnull, os.O_WRONLY), 2)


def evaluate(engine, flag, user):
    v = engine.get_variant(flag, user).variant
    variant = {"name": v.name, "enabled": v.enabled, "feature_enabled": v.feature_enabled}
    if v.payload:
        p = v.payload
        variant["payload"] = p if isinstance(p, dict) else {"type": p.type, "value": p.value}
    return {"enabled": bool(engine.is_enabled(flag, user).is_enabled), "variant": variant}


def answers(text, flags, users):
    engine = UnleashEngine()
    try:
        warning = engine.take_state(text)
    except Exception as e:
        return {"error": str(e)}
    return {"warning": str(warning or ""), "answers": [[evaluate(engine, f, u) for f in flags] for u in users]}


for line in sys.stdin:
    q = json.loads(line)
    out = [answers(d, f, u) for d, f, u in zip(q["documents"], q["flags"], q["users"])]
    print(json.dumps(out), flush=True)
