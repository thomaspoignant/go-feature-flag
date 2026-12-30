# Runs the official Python core of Flagsmith: one JSON document, then one user per line, gives one answer per line.
import json
import sys

from flag_engine.engine import get_evaluation_result
from flagsmith.local_evaluation import LocalEvaluation


def flags(local, user):
    if user.get("identifier") is None:
        return {
            name: [f.enabled, f.value, f.variant, f.reason]
            for name, f in local.environment_flags.items()
        }
    context, _ = local.get_identity_context(user["identifier"], user.get("traits") or {})
    if user.get("key"):
        context = {**context, "identity": {**context["identity"], "key": user["key"]}}
    result = get_evaluation_result(context)["flags"]
    return {
        name: [f["enabled"], f["value"], f["variant"], f["reason"]]
        for name, f in result.items()
    }


try:
    evaluation = LocalEvaluation.from_environment_document(json.loads(sys.stdin.readline()))
    print('{"ready": true}', flush=True)
except Exception as e:
    print(json.dumps({"error": repr(e)}), flush=True)
    sys.exit(1)
for line in sys.stdin:
    try:
        print(json.dumps({"flags": flags(evaluation, json.loads(line))}), flush=True)
    except Exception as e:
        print(json.dumps({"error": repr(e)}), flush=True)
