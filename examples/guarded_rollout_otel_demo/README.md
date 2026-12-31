# Test bed: the OpenTelemetry Demo with the flags of GO Feature Flag

The [OpenTelemetry Demo](https://github.com/open-telemetry/opentelemetry-demo) is a shop made of services in many
languages, with failures that a flag turns on. Here GO Feature Flag serves these flags in place of flagd. Each failure is
a release: `off` is the version in production, `on` is the new version, which is broken. A guarded rollout has to notice.

The services are the published images of the demo 3.2.0, unmodified. Kafka, the accounting, the fraud detection, the
chatbot, Grafana, Jaeger, OpenSearch and Prometheus are left out.

```text
load generator ──> frontend-proxy ──> frontend ──> cart, checkout, payment, ad, ...
                                                     │ flagd API or OFREP      │ traces
                                                     v                         v
              .run/flags/flags.goff.yaml <── relay <── flag-bridge       otel-collector ──> relay /v1/traces
```

## Use

You need Docker, Go and `make`. Nothing is installed outside of this directory.

```shell
make up                                        # builds the relay proxy from this repository, starts the shop
make load RATE=3 USERS=200 CHECKOUT=0.9        # journeys per second, distinct users, share that pays
make flag FLAG=paymentFailure PERCENT=50       # half of the users get the broken payment
make status                                    # CPU, memory, results of the users, evaluations
make reset-flags
make down
```

| Port  | What                                                             | Variable      |
|-------|------------------------------------------------------------------|---------------|
| 18080 | the shop                                                         | `SHOP_PORT`   |
| 11031 | the relay proxy                                                  | `RELAY_PORT`  |
| 18089 | the load generator: `/stats`, `/reset`, `/config`                | `LOAD_PORT`   |
| 18013 | the bridge: `/stats` tells where the user of each flag came from | `BRIDGE_PORT` |

`make up RELAY_SRC=<checkout>` builds the relay proxy from other sources. `make load-config RATE=5` changes the traffic
without a restart. `make help` lists the other commands.

In the results, `buyers.both` counts the users who paid once and failed once. A failure given to a share of the users
leaves it at 0.

## A guarded rollout

The relay proxy reads and writes `.run/flags/flags.goff.yaml`, a copy of `flags.goff.yaml`. Replace the default rule of
`paymentFailure` in the copy, with the traffic running:

```yaml
  defaultRule:
    variation: "off"
    guardedRollout:
      from: "off"
      to: "on"
      steps: [5, 25, 50, 100]
      stepDuration: 30s
      metrics:
        - name: errors
          type: errors
          traces: {}
```

`make logs S=relay` shows the decisions, and the file shows the state.

## The flags

| Flag | Fault | One variation per user |
|------|-------|------------------------|
| `paymentFailure` | the payment throws, the checkout answers 422 | yes |
| `paymentUnreachable` | the checkout calls a wrong address, answers 500 | yes |
| `cartFailure` | emptying the cart hangs: most checkouts end in a 504 after 15 s, the others succeed | yes |
| `adFailure` | 1 call in 10 fails | yes |
| `imageSlowLoad` | late pictures, evaluated in the browser | yes |
| `recommendationCacheFailure` | a cache that grows until the service runs out of memory and restarts | yes, but everybody suffers |
| `adHighCpu`, `adManualGc` | CPU, garbage collections of the ad service | yes, but everybody suffers |
| `productCatalogFailure` | the product `OLJCESPC7Z` cannot be read | no: random for each evaluation |
| `intlShippingSlowdown` | orders sent out of the United States are slow | no: random for each evaluation |
| `emailMemoryLeak` | the messages stay in memory | no: one variation per order |
| `productCatalogLockContention`, `valkeyMemoryPressure`, `failedReadinessProbe` | background tasks | no: use 0 or 100 % |

`kafkaQueueProblems` and the other flags of the services that are left out do not exist here.

The values are free: `paymentFailure` also has `half` and `tenth`, which fail that share of the payments of a user
(`make flag FLAG=paymentFailure VARIATION=tenth PERCENT=50`).

## The bridge

`tools/cmd/bridge` serves the evaluation API of flagd (`flagd.evaluation.v1` and `v2`, over gRPC and Connect) and OFREP,
and asks the relay proxy with OFREP.

Most services evaluate their flags without a targeting key. The bridge looks for the user, in this order: `enduser.id`
then `session.id` in the W3C baggage of the call, the targeting key of the service, the trace ID. `BRIDGE_KEY_SOURCES`
changes the order.

`checkout` uses OFREP (`FLAGD_PROTOCOL`, an option of the demo) because its flagd client does not send the baggage.

## The traces

`make record` writes the traces to a file, `make traces ARGS='-flag paymentFailure -example'` says what they contain. Do
not run `make record` under load: `quote` stops answering while the collector restarts, and the checkouts fail.

- There is one trace per request of the browser, from `frontend-web` (the load generator) down to `payment`. `enduser.id`
  is on the spans of `frontend-web` and `frontend`.
- `cart`, `checkout` and `product-catalog` record a `feature_flag.evaluation` event on their span, `recommendation` a
  `feature_flag` event. They have the variant but no user: `feature_flag.context.id` is missing or empty.
- `payment`, `ad`, `shipping` and `email` record nothing.
- **The bridge adds what is missing**: a span `resolve <flag>` in the trace of the caller, with the event, the variant and
  the user. The demo with flagd does not have it. `BRIDGE_TRACES=false make up` removes it.
- The evaluations of `shipping`, `email` and `product-catalog` reach the bridge without a trace. For `product-catalog`,
  the event on its own span is in the trace of the user; for the other two, nothing is.

The services send their spans after 500 ms instead of 5 s (`OTEL_BSP_SCHEDULE_DELAY`, set in `compose.yaml`). Most spans
are in the collector within 0.8 s of their end; those of `frontend` and `image-provider` take up to 5 s, because these
two images ignore the variable.

## Limits

- 19 containers use about 1.2 GB of memory and 0.8 core at 3 journeys (about 45 requests) per second. On a busy machine
  the shop saturates before 6 journeys per second and healthy requests fail: check `make status` before you blame a flag.
- `make up` recreates the containers whose settings changed. The others can take a minute to find them again and answer
  500 meanwhile: start the traffic after that.
- The load generator does not run a browser. It sends the requests of the pages, asks for the flags as the web SDK does,
  and applies `imageSlowLoad` itself.

`config/postgres-init.sql` and `config/otel-java.yaml` come from the demo (Apache-2.0).
