// Loads environment documents in the official Node.js SDK, in local evaluation, and prints everything it answers.
// Each line of the input is {"documents": [...], "users": [...]}, each line of the output a list per document.
// The first argument is the directory having node_modules.
const { createRequire } = require("node:module");
const readline = require("node:readline");
const { Flagsmith } = createRequire(process.argv[2] + "/x.js")("flagsmith-nodejs");

async function attempt(f) {
  try {
    return JSON.stringify(await f());
  } catch (e) {
    return "fails with " + e.name;
  }
}

async function answers(text, users) {
  const logger = { trace() {}, debug() {}, info() {}, warn() {}, error() {} };
  const client = new Flagsmith({
    environmentKey: "ser.key", enableLocalEvaluation: true, environmentRefreshIntervalSeconds: 3600, logger, retries: 0,
    fetch: async () => new Response(text, { headers: { "Content-Type": "application/json" } }),
  });
  try {
    await client.getEnvironmentFlags();
  } catch (e) {
    await client.close();
    return { error: String(e.cause ?? e) };
  }
  const out = [];
  for (const u of users) {
    if (u.identifier == null) {
      out.push(await attempt(async () => (await client.getEnvironmentFlags()).allFlags()));
      continue;
    }
    out.push(await attempt(async () => (await client.getIdentityFlags(u.identifier, u.traits ?? {})).allFlags()) +
      "\n" + (await attempt(async () => (await client.getIdentitySegments(u.identifier, u.traits ?? {})).map(
        (s) => [s.id, s.name]))));
  }
  await client.close();
  return { answers: out };
}

(async () => {
  for await (const line of readline.createInterface({ input: process.stdin })) {
    const q = JSON.parse(line);
    const out = [];
    for (const d of q.documents) out.push(await answers(d, q.users));
    process.stdout.write(JSON.stringify(out) + "\n");
  }
})();
