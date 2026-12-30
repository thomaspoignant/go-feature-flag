// Loads snapshots in the official JavaScript SDK and prints everything it answers.
// Each line of the input is {"documents": [...], "flags": [...], "users": [...]}, each line of the output a list per
// document. The first argument is the directory having node_modules.
const { createRequire } = require("node:module");
const readline = require("node:readline");
const { FliptClient } = createRequire(process.argv[2] + "/x.js")("@flipt-io/flipt-client-js/node");

// evaluate leaves out the time of the evaluation. It sorts the keys of the segments: their order is not the same in two
// clients having the same snapshot.
function evaluate(f) {
  try {
    return JSON.stringify(f(), (k, v) => {
      if (k === "requestDurationMillis" || k === "timestamp") return undefined;
      return k === "segmentKeys" ? [...v].sort() : v;
    });
  } catch (e) {
    return "fails with " + e.message;
  }
}

async function answers(text, flags, users) {
  let client;
  try {
    client = await FliptClient.init({
      logger: { debug() {}, info() {}, warn() {}, error() {} }, updateInterval: 0,
      fetcher: async () => new Response(text, { headers: { "Content-Type": "application/json" } }),
    });
  } catch (e) {
    return { error: String(e) };
  }
  // The engine keeps the flags in a map, their order changes each time.
  const out = [evaluate(() => client.listFlags().map((f) => JSON.stringify(f)).sort())];
  for (const u of users) {
    const requests = flags.map((flagKey) => ({ flagKey, entityId: u.entityId, context: u.context }));
    out.push([
      evaluate(() => client.evaluateBatch(requests)),
      ...requests.map((r) => evaluate(() => client.evaluateVariant(r)) + "\n" + evaluate(() => client.evaluateBoolean(r))),
    ].join("\n"));
  }
  client.close();
  return { answers: out };
}

(async () => {
  for await (const line of readline.createInterface({ input: process.stdin })) {
    const q = JSON.parse(line);
    const out = [];
    for (const d of q.documents) out.push(await answers(d, q.flags, q.users));
    process.stdout.write(JSON.stringify(out) + "\n");
  }
})();
