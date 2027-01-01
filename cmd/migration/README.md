# GO Feature Flag migration service

Keep the feature flag SDKs you already use, change their URL, and let GO Feature Flag answer them.
Every user keeps the variation they had the day before.

> Status: in development. The table below says what works today.

| Vendor       | Import | Proof | Server SDKs            | Client-side SDKs |
|--------------|--------|-------|------------------------|------------------|
| LaunchDarkly | yes    | yes   | streaming and polling  | yes              |
| Unleash      | yes    | yes   | streaming and polling  | browser          |
| ConfigCat    | yes    | yes   | polling                | JavaScript       |
| GrowthBook   | yes    | yes   | streaming and polling  | JavaScript       |
| Statsig      | yes    | yes   | polling, see Limits    | see Limits       |
| Flagsmith    | yes    | yes   | local, remote, realtime | JavaScript      |
| Flipt        | yes    | yes   | polling and streaming  | JavaScript       |

## 1. Import

```bash
migration import launchdarkly --key production=$LD_SDK_KEY --key staging=$LD_STAGING_SDK_KEY
```

Each environment gives a flag file, `production.yaml`, that you own from now on, and `production.original.json`, the
document of the vendor, kept for the proof. With `--token` and `--project` every environment of a LaunchDarkly project
is found for you.

For the European and federal instances of LaunchDarkly add `--url https://app.eu.launchdarkly.com` or
`--url https://app.launchdarkly.us`.

## 2. Prove

```bash
migration prove --original production.original.json --file production.yaml --random 1000000
migration prove --original production.original.json --file production.yaml --users users.ndjson --random 0
```

Every user is evaluated by the vendor's own open source evaluator, by our engine, and by the vendor's evaluator reading
the document we send to its SDKs. All must give the same value, variation and reason. Differences are printed with
their cause. The command fails when an answer differs. With `--users`, give one evaluation context in JSON per line.
Everything runs on your machine: this command makes no network connection.

Generated users (`--random`) miss some rules: the ones that need several unusual attributes, or an outcome of 0.1%. So the
command then builds users for each rule and each outcome of a split that nobody reached. It changes one attribute at a time
until our engine reaches the part, and compares these users like the others, on both paths. It also tries the values of the
conditions one by one, for a user whose answer depends on them, and values beside them: just under, just over, or with
another case. The members of a saved group of GrowthBook are values too. This takes at most about as long as the generated
users, or a few seconds; `--aim 5` spends five times more, `--aim 0` nothing. There is none with `--random 0`. The report
says how many of the values were tried, and lists the flags with values that were not: a wrong one among them can be missed.
A larger `--aim` tries more of them.

What is still not reached is in the report, in three lists:

- no user can reach it, with the reason: a weight of 0, a flag that is off, a rule hidden by another one, conditions that
  contradict each other, an answer that a required flag never gives. There is nothing to prove, but look at these rules:
  they are often mistakes in the project;
- users reached it, but the evaluator of the vendor cannot be compared for them: not proven;
- no user was found: not proven. One may exist. In a project with very long flags, the search for a reason stops at a
  limit: the report then says for how many parts this search did not finish.

`rule 2 (left out)` is one of these parts. It is for the users who match the conditions of rule 2, but are left out by its
percentage, its coverage or its rollout, or do not have the attribute that it shares: they get the off variation, or the
answer of a rule after it. A percentage inside the conditions of a segment is not listed, it is a condition like the others.

The groups of an experiment of Statsig, and its other rules, are also parts of the layer that serves it.

When the last two are empty, and when every value of the conditions was tried, the report says "Every rule and every
outcome that a user can reach was exercised at least once." This does not prove that every user gets the same answer: a
difference that concerns very few users, such as two rules in another order or an operator that changed, can stay unseen
when none of the compared users meets it. More users (`--random`, `--users`) and a larger `--aim` make this less likely.
With `--json`, see `unreached` for each flag; `certain` is true for the first list.

The evaluators of some vendors evaluate a required flag, or a nested segment, again each time that another one needs it.
When each flag needs the next two, their work doubles at each level. This service evaluates each of them once, but `prove`
and `check` can then compare these flags for a part of the users only, or not at all. They name them, and the exit code
is 2. `prove` can compare a larger part with a smaller `--random`.

Flags with many rules or segments, without this repetition, are compared for every user, and take longer with more users.
In `prove`, they are only compared for a part of the users when this saves minutes: above about 2 billion reads of required
flags and segments for all the users (400 million for Statsig, whose SDK is slower). `check` must stay
fast: it generates fewer users instead, and says so. What few users reach is then maybe not tried; `prove` tries it. `check`
does not try every value of a long list either: `prove` compares the whole list with the original.

Users cannot show everything: one wrong value in a list of 60,000, the value of a rule that starts next year, or an answer
that cannot be compared. So `prove` also imports the original again, in memory, and compares the whole file with the
result: every flag, every segment or group, and every setting of the environment. These do not count:

- the order of the names, the comments, and the way to write a number;
- the `metadata`, except the project of an Unleash flag. No answer depends on it, but the SDKs of Unleash and GrowthBook
  receive it, so an application that reads the description or the type of a flag sees an edit;
- the names of the variations: the import chooses them;
- for Unleash, other ways to write the same thing, like the order of the conditions of a rule.

Everything else does, like the order of a list, even when no answer depends on it today. The report names the flag, the
segment or the setting, and says what changed (`changed` with `--json`).

| Exit code | `prove` | `check` |
|---|---|---|
| 0 | no difference was found, and the file has the same definitions as the original | the file is valid, and no difference was found |
| 1 | an answer differs, some applications would not receive the same flags, or the command failed | an answer differs, or the file is not valid |
| 2 | no difference was found, but a definition is not the one of the original, or some flags were not compared, or not for every user | no difference was found, but some flags were not compared, or not for every user, or the document for the SDKs does not keep them |

After an edit that you wanted, `prove` ends with 1 or 2: look at what it lists. When nobody edited the file, another version
of this command made it: import the original again, and compare the new file.

Answers that the vendor draws at random at each evaluation cannot be compared, and neither can the ones that its evaluator
is the only one to give. The report counts them, and they do not change the exit code when the definition is the same. This
does not prove the import itself: a mistake that it makes in an answer that was not compared is in both definitions.

Most servers receive every flag, but browsers, phones and the Unleash SDKs that ask for a project only some of them.
`prove` also compares these settings, and a change is a difference, with the exit code 1: the client-side availability of
LaunchDarkly, the project of the flags of Unleash, the server-side only flags of Flagsmith and whether it hides the disabled
ones, and the target applications of Statsig, with the applications and the entities of its keys. They are `visibility`
with `--json`.

`check` does not know the original: an edit is there to change the answers, and is not a mistake. For the flags with answers
that were not compared, it looks at the document that the SDKs receive: the exit code is 2 when this document does not keep
what you wrote. Use `prove` to compare an edited file with the original.

## 3. Serve

```yaml
# migration.yaml
listen: ":1032"
environments:
  - name: production
    vendor: launchdarkly
    serverKeys: ["${LD_SDK_KEY}"] # the key your applications already use
    file: production.yaml
```

```bash
migration serve --config migration.yaml
```

Then point the SDK at it, for example in Go:

```go
config.ServiceEndpoints = ldcomponents.RelayProxyEndpoints("http://localhost:1032")
```

An edited flag file reaches connected applications within about a second. An invalid one is refused, and the previous flags stay
in use; `lastChangeRefused` in `GET /migration/health` then says so, and the log says why. The health check answers 503
until every environment is loaded: an invalid file at the start only stops its own environment.

`disable: true` switches a flag off for everybody, with the same rule for every vendor. The flag serves its `offVariation`;
without one, a boolean flag serves `false` and any other flag is refused, so give an `offVariation` to the flags that you
may have to switch off in a hurry. In Flagsmith and Unleash a flag is on or off besides its value: it is then off. A few
flags are exported by LaunchDarkly or Flipt as disabled with nothing to serve: `extra.offIsApplicationDefault` marks them,
and applications use their own default value.

Check a file after each edit: the service refuses a whole file for one mistake, and a flag that you wanted to switch off
would then stay on. A field name that does not exist, like `disabled` instead of `disable`, is a mistake too. `check`
fails in the same cases, and lists the flags that need an `offVariation`. It also generates users from the file and fails
when the SDKs, reading the document they would receive, would not give the same answers as the service. It generates
fewer of them for a project with thousands of rules or very long lists.

```bash
migration check production.yaml
```

A change that removes flags or segments waits until the file has stayed the same for five polls, in case it is still being
written. Every other change is used at the next poll. Writing another file and renaming it is always safer.

Start this service before the applications. Most SDKs recover by themselves when it was down, but two of them do not: the
GrowthBook JavaScript SDK in streaming mode needs a call to `refreshFeatures()`, and the Flipt JavaScript SDK must be
created again.

Prefer JSON to YAML for a flag file of several megabytes: the service reads it several times faster and with less memory.

## A free Edge in front of your Unleash server

The service can also stay in sync with the vendor's own server instead of reading a flag file. For Unleash it then does
the work of Unleash Edge: your SDKs connect to it, it checks their tokens, answers browsers itself, groups the usage
numbers and sends them to your server.

```yaml
environments:
  - name: production
    vendor: unleash
    serverKeys: ["${UNLEASH_BACKEND_TOKEN}"]
    clientKeys: ["${UNLEASH_FRONTEND_TOKEN}"]
    upstream:
      url: https://unleash.example.com/api
      token: ${UNLEASH_BACKEND_TOKEN}
      backup: production.backup.json # the last known flags, to restart while the server is down
```

The SDKs use `http://localhost:1032/api`, or `http://localhost:1032/api/frontend` for browsers. While Unleash is down,
the flags are still served, and the usage numbers wait in memory (up to 64 MB). They are lost if this service stops in
the meantime.

## Compare in production with OpenFeature

An application that uses OpenFeature can run its current provider and this service side by side before it switches. The
service speaks OFREP, the protocol of OpenFeature, with the same server key (`X-API-Key` or `Authorization: Bearer`).
For Flipt it takes the same credentials as the evaluation API: the token, with `X-Flipt-Namespace` and
`X-Flipt-Environment` when they are not the default ones.

In Go, [`sidebyside`](sidebyside/sidebyside.go) is a strategy for the multi-provider:

```go
provider, err := multi.NewProvider(multi.StrategyCustom,
	multi.WithProvider("launchdarkly", currentProvider),
	multi.WithProvider("goff", ofrep.NewProvider("http://localhost:1032", ofrep.WithApiKeyAuth(sdkKey))),
	multi.WithCustomStrategy(sidebyside.Strategy(sidebyside.Options{
		Current: "launchdarkly",
		Report:  func(c sidebyside.Comparison) { count(c.Flag, c.Result) },
	})))
```

The application always gets the answer of its current provider and never waits for this service. Each evaluation is
reported as `same`, `different`, `missing`, `failed` or `skipped` (too many comparisons at once: raise `MaxInFlight`).
Only `same` proves something.

In another language, the comparison strategy of the multi-provider works with OFREP too, with the current provider as
the fallback. Check how it behaves when a provider fails: in Go, it serves the default value of the application, so an
outage of this service would reach your users. A flag that only one provider knows may not be reported either.

For Unleash, the value is the payload of the variant, or whether the flag is on when it has none. A flag that serves the default value of the application is answered
`FLAG_NOT_FOUND`, since the service does not know this value.

## The flag file

It uses the words of the GO Feature Flag file (`variations`, `targeting`, `defaultRule`, `disable`), plus what is
needed to be exact: ordered buckets, the vendor's bucketing method, typed conditions, `offVariation`, `requires` and
`segments`. See [flagfile](flagfile/flagfile.go). **Only this service evaluates it for now**: the relay proxy and the
OpenFeature providers do not know these fields.

In YAML, keep the quotes around texts that look like a number, a date or a boolean, like `"7941503e10"` or `"12:30:45"`.
The import writes them. If another tool saves the file, check that it kept them, or use JSON. A file has only one YAML
document: a second one after `---` is refused.

## Limits

- LaunchDarkly, all SDKs: the answers follow the Go SDK. The other SDKs of LaunchDarkly do not always agree with it (dates,
  regular expressions and semantic versions with unusual values), but each one gives the same answer with this service
  as with the original document. Exceptions, all with a warning at import: a second list of users for the same variation
  is only read by the Rust SDK, and an incomplete definition (without a `key` or a `salt` for example, LaunchDarkly always
  sends them) is completed like the Go SDK does, while other SDKs refuse the original one or answer differently.
- LaunchDarkly, unusual contexts: the Go SDK misreads whole numbers of more than 64 bits written with all their digits,
  and emojis written as `\ud83d\ude00`; this service reads them right. When an old user has the same attribute at the
  top and in `custom`, the SDK keeps the last one of the text; this service does not know the order.
- LaunchDarkly, whole numbers of a definition that do not fit in a signed 64-bit integer: the SDKs receive every digit, in
  YAML and in JSON, and each one reads them as it did with LaunchDarkly. The Go SDK gives another number, the Python and
  Ruby ones give every digit, the others round it. `prove` counts the answers that depend on them as not compared.
- LaunchDarkly, browsers and phones: put the environment id and the mobile key in `clientKeys`. `secureMode: true` requires
  the hash of the context. The SDKs for edge platforms read a key-value store filled by LaunchDarkly: changing a URL is
  not enough for them.
- LaunchDarkly: usage events are accepted and dropped. The members of big segments are not in the imported document;
  the import prints a warning for each of them.
- Flagsmith: its Go SDK and the Python core of its server read an identity override in another way when a segment uses
  the value of a flag. The own answers of this service are those of the Python core. `prove` compares with the Go SDK, or
  with the Python core when `MIGRATION_FLAGSMITH_PYTHON` names an interpreter having it. A context with `"engine": "go"`
  next to `identifier` and `traits` gets the answers of the Go SDK from our engine. `prove` writes it in every user, also in
  the ones of `--users`, so that both sides follow the same evaluator (it removes it for the Python core). They differ for
  the users whose place is exactly the limit of a percentage, about 1 in 10,000 for each limit: the Go SDK even gives an
  option of 0% to the first place. Some malformed documents are refused, others are accepted with a warning.
- Flagsmith: segments can read the name of the environment, which is `source.environment` in the flag file. Keep the name
  that Flagsmith uses. When the document has no name, `source.environment` holds the label given to the import, for
  display only, and `extra.environmentName: ""` says what the conditions on `$.environment.name` read. Files imported
  before this field read the label: import them again if a segment uses the name.
- Flagsmith: the traits of the users are not stored. SDKs in remote evaluation must send, with each request, every trait
  used by a segment.
- Unleash, browsers without a proxy in front of the service: the address of a user is written `10.0.0.1`, as Edge does. An
  Unleash server that also listens on IPv6 writes `::ffff:10.0.0.1`, which matches no IPv4 range. Behind a proxy, the first
  address of `X-Forwarded-For` is used as it is written, like the Unleash server.
- Flipt, keys: an application that sends `x-flipt-environment` needs a key written `<environment>/<namespace>/<token>` in
  `serverKeys` or `clientKeys`, and the environments served that share a token, one per
  namespace, need `<namespace>/<token>`.
- Flipt: its server and the engine inside its SDKs do not always agree. This service answers like the server, and `prove`
  compares with the engine of the SDKs: it adds `"engine": "client"` to the users of `--users` itself. An
  environment is one namespace. Write a key `<namespace>/<token>` when a token opens several namespaces, and
  `<namespace>/no-token` when Flipt has no authentication. Browser SDKs that evaluate locally download every rule, so
  their token must be in `serverKeys`. A `<namespace>/no-token` in
  `clientKeys` opens only the evaluation API. That API answers like the version of Flipt in `source.version`, which the
  import reads or `--server-version` gives. It was compared with Flipt 1.38.0, 1.62.2 and the 2.x development branch.
- GrowthBook: the document has the same fields as the original one; only `dateUpdated` changes, with the time of the flag
  file. With `decryptionKey: ${NAME}` in the environment, the flags, saved groups, experiments, contextual
  bandits and interleavings are always sent encrypted, wherever they come from. The service does not start with an
  invalid key, nor with a key for another vendor. Without it they are sent in clear, which the SDKs accept; the import
  prints a warning when GrowthBook encrypted them.
- GrowthBook, flag file edited by hand: the service refuses what the SDKs would read in another way. A split between
  several variations needs `kind: experiment` and a different name for each variation, the default rule only has a
  variation, prerequisites come before the other conditions, and the operators have no `$`.
- ConfigCat: the document has the same fields as the original one, but `p.u` is empty and `p.r` is 0, so that no SDK goes
  back to ConfigCat.
- ConfigCat, older SDKs: those that read `config_v5.json` (Go 6 to 8, Node 6 to 10, Python 6 to 8) or `config_v4.json`
  (Go 4 and 5, Node 4 and 5) get the same flags, except the ones that their format cannot express: several conditions in a
  rule, a condition on another flag, percentages inside a rule or on another attribute than the identifier, hashed
  values, and the conditions added since (dates, starts or ends with, arrays). These flags are left out, so the
  application uses its default value; the import prints a warning with the reason for each of them. The hashed values
  are common in ConfigCat: write them in clear in the flag file (`isOneOf` instead of `isOneOfHashed`) to serve them.
- Statsig: the answers of imported projects were checked independently in the Go, Node.js, Python and browser SDKs, not in
  the others (Java, .NET, Ruby, PHP, phones). The SDKs of Statsig do not always agree with each other: the import warns,
  and each SDK keeps its own answers. An edit after the import gives the same answers in the Go, Node.js and Python SDKs
  (old and new), or is refused with the reason; what the import kept as Statsig wrote it (`asImported` and `original`)
  is dropped from the part that you edit. Import again the files made before `asImported` existed.
- Statsig, users that the SDKs do not read alike, whatever the flag file says: without a `userID`, the Go SDK and the
  shared core give different answers; an attribute that is not of the type of its condition (a text compared with a
  number, a number with a version) can match in some SDKs only, or fail the whole flag in the older Python SDK; the older
  Node.js SDK also finds an id or an environment written with other capital letters; two times in the same second are
  equal for the Go SDK; each SDK has its own table of browsers and countries. With a regular expression, the older
  Python SDK ignores a line break at the end of the attribute, and the older Node.js SDK counts an emoji as two
  characters and never matches 1,000 characters or more.
- Statsig, a flag edited after the import keeps the conditions that you do not touch, also those that the SDKs never read
  alike. The common one is "before DATE" alone: users without the attribute match in the Go SDK only. Add
  `{op: after, attribute: ..., values: [100000000000]}` to the same `all` to make them agree.
- Statsig, regular expressions (`str_matches`) edited by hand mean what they mean in Go, and the SDKs receive an equal
  one that they all read alike: `\w`, `\d` and `\s` are sent as lists of characters. Refused: `\b`, `(?m)`, long lists such
  as `\pL`, and a pattern that matches an empty text, unless `{op: str_contains_any, attribute: ..., values: [""]}` is in
  the same `all`, to leave out the users without the attribute.
- Statsig, `defaultRule` can serve another variation than `offVariation`, and a rule can have a `variation` without
  `split`: the SDKs receive a last rule for everybody named `default`, and a rule for 100% of the users.
- Statsig, an operator that needs a list and has one value (`"targetValue": 335`) follows the Go SDK: `any` never matches
  and `none` always does. The older Python SDK does not start with a `user_bucket` like this. The import warns.
- Statsig, a trained autotune draws the group of the users who explore at random, at each evaluation. `prove` counts
  these answers apart and compares the others.
- Statsig: when a flag needs more than 50 other gates, `prove` and `check` evaluate most users on a copy of the document
  where the required gates are named `segment:…`, because the Go SDK is very slow otherwise. The names do not change its
  answers, and about one user in 500 is still evaluated with the original document.
- Unleash: what Unleash draws at random cannot be compared; `prove` counts those answers apart. The official SDKs do
  not agree with each other on some rare cases, listed in [vendors/unleash](vendors/unleash/doc.go).

## Development

This is a separate Go module, so that the vendors' packages never reach the users of the GO module or the relay proxy.
`vendors/` holds our implementation and never imports a vendor's evaluator; `reference/` holds the vendors' evaluators,
used by `prove` only.

```bash
go test ./...
MIGRATION_SEED=1000 MIGRATION_ENVIRONMENTS=400 MIGRATION_USERS=2500 go test ./reference/launchdarkly -run TestSameAnswers -v
```
