// Connects an official SDK of Statsig to a service, and prints the values that it gives.
//
// node sdk.cjs legacy|core <directory where statsig-node and @statsig/statsig-node-core are installed>
//
// Each line of the input has the URL of the service, and for each environment its key, flags and users. The output has
// one line for each, with [value, id of the rule] by environment, user and flag, or null for what the SDK does not have.
// They are not compared here.
const path = require('path');
const readline = require('readline');

const [, , which, modules] = process.argv;
const load = (name) => require(path.join(path.resolve(modules), 'node_modules', name));
const attempt = (f) => {
  try {
    return f();
  } catch (e) {
    return ['fails', String(e).slice(0, 200)];
  }
};

async function legacy(url, key) {
  const { StatsigServer } = load('statsig-node');
  const s = new StatsigServer(key, { api: `${url}/v1`, disableDiagnostics: true, initStrategyForIP3Country: 'await' });
  await s.initializeAsync();
  return {
    value(kind, name, user) {
      switch (kind) {
        case 'gate': {
          const g = s.getFeatureGateWithExposureLoggingDisabledSync(user, name);
          return [g.value, g.ruleID];
        }
        case 'layer': {
          const l = s.getLayerWithExposureLoggingDisabledSync(user, name);
          return [l._value, l.getRuleID()];
        }
        case 'config': {
          const c = s.getExperimentWithExposureLoggingDisabledSync(user, name);
          return [c.value, c.getRuleID()];
        }
        default:
          return null; // the autotunes
      }
    },
    user: (u) => u,
    close: () => s.shutdown(),
  };
}

async function core(url, key) {
  const { Statsig, StatsigUser } = load('@statsig/statsig-node-core');
  const s = new Statsig(key, {
    specsUrl: `${url}/v2/download_config_specs`, logEventUrl: `${url}/v1/log_event`, idListsUrl: `${url}/v1/get_id_lists`,
    enableIdLists: true, waitForCountryLookupInit: true, waitForUserAgentInit: true, outputLogLevel: 'none',
  });
  await s.initialize();
  const o = { disableExposureLogging: true };
  return {
    value(kind, name, user) {
      switch (kind) {
        case 'gate': {
          const g = s.getFeatureGate(user, name, o);
          return [g.value, g.ruleID];
        }
        case 'layer': {
          const l = s.getLayer(user, name, o);
          return [l.__value, l.ruleID];
        }
        default: {
          const c = s.getExperiment(user, name, o);
          return [c.value, c.ruleID];
        }
      }
    },
    user: (u) => new StatsigUser(u),
    close: () => s.shutdown(),
  };
}

async function answers(url, e) {
  const sdk = await { legacy, core }[which](url, e.key);
  const all = e.users.map((u) => {
    const user = sdk.user(u);
    return e.flags.map((flag) => {
      const at = flag.indexOf(':');
      return attempt(() => sdk.value(flag.slice(0, at), flag.slice(at + 1), user));
    });
  });
  await sdk.close();
  return all;
}

(async () => {
  for await (const line of readline.createInterface({ input: process.stdin })) {
    const q = JSON.parse(line);
    const out = [];
    for (const e of q.environments) out.push(await answers(q.url, e));
    process.stdout.write(`${JSON.stringify(out)}\n`);
  }
  process.exit(0);
})();
