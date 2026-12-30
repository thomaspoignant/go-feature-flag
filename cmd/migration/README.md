# GO Feature Flag migration service

Keep the feature flag SDKs you already use, change their URL, and let GO Feature Flag answer them.
Every user keeps the variation they had the day before.

> Status: in development. The table below says what works today.

| Vendor       | Import | Proof | Server SDKs            | Client-side SDKs |
|--------------|--------|-------|------------------------|------------------|
| LaunchDarkly | yes    | yes   | streaming and polling  | not yet          |

## 1. Import

```bash
migration import launchdarkly --key production=$LD_SDK_KEY --key staging=$LD_STAGING_SDK_KEY
```

Each environment gives a flag file, `production.yaml`, that you own from now on, and `production.original.json`, the
document of the vendor, kept for the proof. With `--token` and `--project` every environment of a LaunchDarkly project
is found for you.

## 2. Prove

```bash
migration prove --original production.original.json --file production.yaml --random 1000000
migration prove --original production.original.json --file production.yaml --users users.ndjson --random 0
```

Every user is evaluated by the vendor's own open source evaluator, by our engine, and by the vendor's evaluator reading
the document we send to its SDKs. All must give the same value, variation and reason. Differences are printed with
their cause, and so are the rules that no user reached, because nothing is proven for them. The command fails when an
answer differs. With `--users`, give one evaluation context in JSON per line.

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
in use. `GET /migration/health` answers 503 until every environment is loaded.

## The flag file

It uses the words of the GO Feature Flag file (`variations`, `targeting`, `defaultRule`, `disable`), plus what is
needed to be exact: ordered buckets, the vendor's bucketing method, typed conditions, `offVariation`, `requires` and
`segments`. See [flagfile](flagfile/flagfile.go). **Only this service evaluates it for now**: the relay proxy and the
OpenFeature providers do not know these fields.

## Limits

- LaunchDarkly: usage events are accepted and dropped. The members of big segments are not in the imported document;
  the import prints a warning for each of them.

## Development

This is a separate Go module, so that the vendors' packages never reach the users of the GO module or the relay proxy.
`vendors/` holds our implementation and never imports a vendor's evaluator; `reference/` holds the vendors' evaluators,
used by `prove` only.

```bash
go test ./...
MIGRATION_ENVIRONMENTS=400 MIGRATION_USERS=2500 go test ./reference/launchdarkly -run TestSameAnswers -v
```
