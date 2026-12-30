# Loads environment documents in the official Python SDK, in local evaluation, and prints everything it answers.
# Each line of the input is {"documents": [...], "users": [...]}, each line of the output a list per document.
import json
import sys

from flagsmith import Flagsmith
from flagsmith.offline_handlers import OfflineHandler


class Document(OfflineHandler):
    def __init__(self, text):
        self.document = json.loads(text)

    def get_environment(self):
        return self.document


def attempt(f):
    try:
        return repr(f())
    except Exception as e:
        return "fails with " + type(e).__name__


def answers(text, users):
    try:
        client = Flagsmith(offline_mode=True, offline_handler=Document(text))
    except Exception as e:
        return {"error": repr(e)}

    def one(user):
        if user.get("identifier") is None:
            return attempt(lambda: client.get_environment_flags().all_flags())
        args = user["identifier"], user.get("traits") or {}
        flags = attempt(lambda: client.get_identity_flags(*args).all_flags())
        return flags + "\n" + attempt(lambda: client.get_identity_segments(*args))

    return {"answers": [one(u) for u in users]}


for line in sys.stdin:
    q = json.loads(line)
    print(json.dumps([answers(d, q["users"]) for d in q["documents"]]), flush=True)
