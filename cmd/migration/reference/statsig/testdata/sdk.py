"""Connects an official SDK of Statsig to a service, and prints the values that it gives.

python3 sdk.py legacy|core

The input and the output are the ones of sdk.cjs. statsig and statsig-python-core must be installed for this python3.
"""
import json
import logging
import os
import sys

which = sys.argv[1]
logging.disable(logging.CRITICAL)
# The SDKs write on the standard output too.
answers_to = os.fdopen(os.dup(1), "w")
os.dup2(2, 1)


def fields(u):
    return {
        "user_id": u.get("userID") or "", "email": u.get("email"), "ip": u.get("ip"), "user_agent": u.get("userAgent"),
        "country": u.get("country"), "locale": u.get("locale"), "app_version": u.get("appVersion"),
        "custom": u.get("custom"), "private_attributes": u.get("privateAttributes"), "custom_ids": u.get("customIDs"),
    }


class Legacy:
    def __init__(self, url, key):
        from statsig import StatsigOptions
        from statsig.statsig_server import StatsigServer

        self.sdk = StatsigServer()
        self.sdk.initialize(key, StatsigOptions(api=url + "/v1", disable_diagnostics=True))

    def user(self, u):
        from statsig import StatsigUser

        user = StatsigUser(**fields(u))
        user._statsig_environment = u.get("statsigEnvironment")
        return user

    def value(self, kind, name, user):
        if kind == "gate":
            g = self.sdk.get_feature_gate(user, name, False)
            return [g.value, g.rule_id]
        if kind == "layer":
            g = self.sdk.get_layer(user, name, False)
            return [g.get_values(), g.rule_id]
        if kind == "config":
            g = self.sdk.get_config(user, name, False)
            return [g.value, g.rule_id]
        return None  # the autotunes

    def close(self):
        self.sdk.shutdown()


class Core:
    def __init__(self, url, key):
        from statsig_python_core import Statsig, StatsigOptions

        o = StatsigOptions()
        o.specs_url = url + "/v2/download_config_specs"
        o.log_event_url = url + "/v1/log_event"
        o.id_lists_url = url + "/v1/get_id_lists"
        o.enable_id_lists = True
        o.output_log_level = "none"
        o.wait_for_country_lookup_init = True
        o.wait_for_user_agent_init = True
        self.sdk = Statsig(key, o)
        self.sdk.initialize().wait()

    def user(self, u):
        from statsig_python_core import StatsigUser

        user = StatsigUser(**fields(u))
        if u.get("statsigEnvironment"):
            user.statsig_environment = u["statsigEnvironment"]
        return user

    def value(self, kind, name, user):
        import statsig_python_core as core

        if kind == "gate":
            g = self.sdk.get_feature_gate(user, name, core.FeatureGateEvaluationOptions(True))
        elif kind == "layer":
            g = self.sdk.get_layer(user, name, core.LayerEvaluationOptions(True))
            return [g.get_value(), g.rule_id]
        else:
            g = self.sdk.get_experiment(user, name, core.ExperimentEvaluationOptions(True))
        return [g.value, g.rule_id]

    def close(self):
        self.sdk.shutdown().wait()


def attempt(sdk, flag, user):
    kind, name = flag.split(":", 1)
    try:
        return sdk.value(kind, name, user)
    except BaseException as e:  # the core panics
        return ["fails", repr(e)[:200]]


def answers(url, e):
    sdk = {"legacy": Legacy, "core": Core}[which](url, e["key"])
    users = [sdk.user(u) for u in e["users"]]
    out = [[attempt(sdk, flag, user) for flag in e["flags"]] for user in users]
    sdk.close()
    return out


for line in sys.stdin:
    q = json.loads(line)
    print(json.dumps([answers(q["url"], e) for e in q["environments"]]), file=answers_to, flush=True)
os._exit(0)
