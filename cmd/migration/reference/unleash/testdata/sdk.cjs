// Loads documents in the official Node.js SDK and prints everything it answers.
// Each line of the input is {"documents": [...], "flags": [[...], ...], "users": [[...], ...]}, with the flags and the
// users of each document. Each line of the output is a list per document. The first argument is the directory having
// node_modules.
const { join } = require("node:path");
const readline = require("node:readline");
const lib = join(process.argv[2], "node_modules/unleash-client/lib");
const Client = require(join(lib, "client")).default;
const { defaultStrategies } = require(join(lib, "strategy"));

function evaluate(client, flag, user) {
  try {
    const v = client.getVariant(flag, user);
    const variant = { name: v.name, enabled: v.enabled, feature_enabled: v.feature_enabled };
    if (v.payload) variant.payload = v.payload;
    return { enabled: client.isEnabled(flag, user, () => false), variant };
  } catch (e) {
    return "fails with " + e.message;
  }
}

function answers(text, flags, users) {
  const doc = JSON.parse(text);
  const features = new Map(doc.features.map((f) => [f.name, f]));
  const segments = new Map(doc.segments.map((s) => [s.id, s]));
  const repository = {
    getToggle: (n) => features.get(n), getSegment: (i) => segments.get(i), getToggles: () => [...features.values()],
  };
  const client = new Client(repository, defaultStrategies);
  client.on("error", () => {});
  return { answers: users.map((u) => flags.map((f) => evaluate(client, f, u))) };
}

(async () => {
  for await (const line of readline.createInterface({ input: process.stdin })) {
    const q = JSON.parse(line);
    process.stdout.write(JSON.stringify(q.documents.map((d, i) => answers(d, q.flags[i], q.users[i]))) + "\n");
  }
})();
