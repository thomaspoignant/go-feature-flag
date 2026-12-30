// Compares the answers of the JS SDK on the original documents and on ours. Run by TestSameAnswersInJavaScript.
const { createRequire } = require("module"), { isDeepStrictEqual } = require("util"), path = require("path");
const [, , directory, cases] = process.argv;
const { GrowthBookClient } = createRequire(path.join(directory, "package.json"))("@growthbook/growthbook");
console.warn = console.error = () => {};

// The SDK compares the text of the objects: the users have their keys in both orders.
const order = (v, reverse) => {
  if (Array.isArray(v)) return v.map((x) => order(x, reverse));
  if (v === null || typeof v !== "object") return v;
  const keys = Object.keys(v).sort();
  if (reverse) keys.reverse();
  return Object.fromEntries(keys.map((k) => [k, order(v[k], reverse)]));
};

const answer = (client, flag, attributes) => {
  try {
    const { value, source, ruleId, experimentResult } = client.evalFeature(flag, { attributes });
    return JSON.stringify({ value, source, ruleId, experimentResult });
  } catch {
    return "error";
  }
};

const count = { same: 0, different: 0, errors: 0, examples: [] };
for (const { original, ours, flags, users } of require(cases)) {
  const [a, b] = [original, ours].map((payload) => {
    const client = new GrowthBookClient({});
    client.initSync({ payload });
    return client;
  });
  users.forEach((user, i) => {
    const attributes = order(user, i % 2 === 1);
    for (const flag of flags) {
      const want = answer(a, flag, attributes), got = answer(b, flag, attributes);
      if (want === "error") count.errors++;
      if (want === got) count.same++;
      else if (count.different++ < 3) {
        count.examples.push({ flag, want, got, attributes, original: original.features[flag], ours: ours.features[flag] });
      }
    }
  });
}
console.log(JSON.stringify(count));
