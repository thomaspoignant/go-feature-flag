---
sidebar_position: 25
description: A guarded rollout releases a variation step by step and rolls it back when the telemetry shows that it does harm.
---

# 🛡️ Guarded rollout

## Overview
A **guarded rollout** releases a new variation to more and more users, like a [progressive rollout](./progressive).
The difference is that it watches what the variation does. The relay proxy compares the users who get the new variation with the users who still get the old one:

- If the new variation has more errors, is slower or converts less, everybody goes back to the old variation.
- If nothing is wrong, the percentage goes up to the next step.
- If there is not enough data to know, the percentage does not move.

A progressive rollout only follows the clock. Use a guarded rollout when you can measure the effect of the release.

:::info
A guarded rollout is executed by the **relay proxy**, when the option [`guard`](../../relay-proxy/configure-relay-proxy#guard) is enabled.
If you use the GO module without a relay proxy, `guardedRollout` is ignored and the rule serves its `variation`.
:::

## How it works
You write the plan of the release in the field `guardedRollout` of a rule. The relay proxy executes it by updating the same rule in your flag file:

- During the release it writes a `progressiveRollout` that serves the approved percentage.
- At the end it writes the final `variation`.
- It explains each change in `guardedRollout.state`.

The evaluation of the flags does not change. It works with every SDK, whatever its version, including the ones that evaluate the flags in your application.
If the relay proxy stops, the flag stays on the last approved percentage.

The rest of your file is not modified: your comments and the order of your fields are kept.

A user who gets the new variation keeps it when the percentage goes up.

## Quick start with Prometheus

### 1. Expose your metrics per variation
Your application needs a counter of the requests and a counter of the failures (or one counter with the status as a label), with a label `variation` that contains the **name of the variation** the user got.

```text
http_requests_total{route="/checkout", code="200", variation="old"} 9120
http_requests_total{route="/checkout", code="500", variation="new"} 3
http_request_duration_seconds_bucket{route="/checkout", le="0.25", variation="new"} 88
```

Every OpenFeature SDK returns the name of the variation in the evaluation details.

### 2. Enable the guarded rollouts in the relay proxy

```yaml title="goff-proxy.yaml"
retrievers:
  - kind: file
    path: /goff/flags.goff.yaml
authorizedKeys:
  admin:
    - my-admin-key
guard:
  enabled: true
  prometheus:
    url: http://prometheus:9090
```

The relay proxy writes in your flag file, check that [it is allowed to do it](#where-the-flag-file-can-be-stored).

### 3. Describe the release

```yaml title="flags.goff.yaml"
new-checkout:
  variations:
    old: false
    new: true
  defaultRule:
    variation: old
# highlight-start
    guardedRollout:
      to: new
      stepDuration: 5m
      metrics:
        - name: checkout errors
          type: errors
          total: http_requests_total{route="/checkout"}
          bad: http_requests_total{route="/checkout",code=~"5.."}
        - name: checkout latency
          type: latency
          histogram: http_request_duration_seconds_bucket{route="/checkout"}
# highlight-end
```

The selectors are the raw counters: do not use `rate()` or `sum()`, the relay proxy does it.

:::tip
The relay proxy cannot see a problem before Prometheus does. If you want a rollback in seconds, use a short `scrape_interval` for this application, for example `1s` or `2s`.
:::

### 4. Follow the release

```shell
curl -H "X-API-Key: my-admin-key" http://localhost:1031/admin/v1/guard/releases
```

The response gives the current percentage, what the release is waiting for, and the numbers behind each decision.
The same explanation is in your flag file:

```yaml title="flags.goff.yaml"
  defaultRule:
    variation: old
    guardedRollout:
      to: new
      # ...
      state:
        status: rolledBack
        step: 1
        percentage: 0
        started: 2026-03-02T10:00:30Z
        since: 2026-03-02T10:05:41Z
        reason: 'checkout errors: failures 9.80% (24 of 245) with the new variation, 0.51% (24 of 4710) with the old one'
```

## Quick start with OpenTelemetry traces
If your services are already traced, you do not need any metric per variation.
A trace belongs to the variation that was evaluated in any of its spans, so an error in a service that knows nothing about the flag is also counted.

### 1. Record the flag evaluations in your traces
Add the OpenTelemetry hook of OpenFeature in the service that evaluates the flag. The relay proxy reads these attributes on the spans or on their events:

| Attribute                                                 | Description                                                                                                                                                                                                 |
|-----------------------------------------------------------|-------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| `feature_flag.key`                                        | The name of the flag.                                                                                                                                                                                       |
| `feature_flag.result.variant` _(or `feature_flag.variant`)_ | The name of the variation.                                                                                                                                                                                |
| `feature_flag.context.id`<br/>*(optional)*                | The user. A user who fails many times counts once per minute. If it is missing, `enduser.id`, `user.id` and `session.id` are used. Without any of them, every trace is considered as a different user: send at least a session for the visitors who are not logged in, or a few busy ones can look like many users and undo a healthy release. |

### 2. Send the traces to the relay proxy

```yaml title="goff-proxy.yaml"
guard:
  enabled: true
  traces:
    enabled: true
```

The relay proxy receives them with OTLP/HTTP on `POST /v1/traces`. The easiest way is to add an exporter to your OpenTelemetry collector:

```yaml title="collector.yaml"
exporters:
  otlphttp/goff:
    endpoint: http://relay-proxy:1031
    headers:
      X-API-Key: my-evaluation-key # only if the relay proxy requires an API key
service:
  pipelines:
    traces:
      receivers: [otlp]
      exporters: [otlphttp/goff] # next to the exporters you already have
```

:::tip
The SDKs of OpenTelemetry send the spans every 5 seconds. Set the environment variable `OTEL_BSP_SCHEDULE_DELAY=500` in your services to detect the problems faster.
:::

### 3. Describe the release

```yaml title="flags.goff.yaml"
new-checkout:
  variations:
    old: false
    new: true
  defaultRule:
    variation: old
    guardedRollout:
      to: new
      metrics:
        - name: errors
          type: errors
          traces: {} # the root span of the trace
        - name: checkout latency
          type: latency
          traces:
            service: checkout
        - name: orders
          type: conversion
          traces:
            converted: PlaceOrder
```

A trace has failed when one of its spans has the status `Error`, an HTTP status of 500 or more, or a gRPC code that is the fault of the server.

## Format
The durations are written like `30s`, `5m` or `1h30m`.

### `guardedRollout`

| Field                                    | Description                                                                                                                                                                                                                                                                       |
|------------------------------------------|-----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| **`to`**                                 | The variation to release.                                                                                                                                                                                                                                                         |
| **`metrics`**                            | What is compared between the two variations, [see below](#metrics). At least one is required.                                                                                                                                                                                      |
| **`from`**<br/>*(optional)*              | The variation served today.<br/>**Default: the `variation` of the rule.**                                                                                                                                                                                                         |
| **`steps`**<br/>*(optional)*             | The percentages of users who get the new variation. They must increase and finish with 100.<br/>**Default: `[1, 5, 25, 50, 100]`**                                                                                                                                                |
| **`stepDuration`**<br/>*(optional)*      | The shortest time spent on each step, at least `1s`.<br/>**Default: `5m`**                                                                                                                                                                                                        |
| **`maxStepDuration`**<br/>*(optional)*   | How long a step can wait for `minSamples` or for a small doubt to disappear. After that the release continues, but never while the new variation looks worse than the old one.<br/>**Default: 4 times `stepDuration`**                                                                                            |
| **`minSamples`**<br/>*(optional)*        | How many outcomes of the new variation are needed to leave a step.<br/>**Default: `100`**                                                                                                                                                                                         |
| **`baseline`**<br/>*(optional)*          | How long the telemetry is watched before the first user gets the new variation.<br/>**Default: `stepDuration`, with a maximum of `30s`**                                                                                                                                          |
| **`settle`**<br/>*(optional)*            | The time needed by a new percentage to be served everywhere. Increase it if your SDKs or your other relay proxies refresh their flags less often.<br/>**Default: `5s`**                                                                                                          |
| **`holdback`**<br/>*(optional)*          | The percentage of users who keep the old variation during the last step. Without them there is nobody to compare with. They get the new variation when the release is completed.<br/>**Default: `5`**                                                                              |
| **`falseRollback`**<br/>*(optional)*     | The accepted probability to roll back a release that does no harm. A smaller value needs more data to roll back.<br/>**Default: `0.0005`** _(1 release out of 2000)_                                                                                                                |
| **`blindAfter`**<br/>*(optional)*        | How long the telemetry can be silent before the release is held.<br/>**Default: `30s`**                                                                                                                                                                                           |
| **`rollbackWhenBlind`**<br/>*(optional)* | Rolls back a release that has no telemetry for that long. Just after a start, it waits at least 3 minutes, because the time between two scrapes is not known yet.<br/>**Default: never, the percentage is held**                                                                                                                                                                          |
| **`exposures`**<br/>*(optional)*         | A PromQL selector that counts the evaluations of this flag, with the label `variation`. It helps to notice a variation that is served but never reports anything, because it crashes for example. Without it, a release that makes both variations partly silent is not noticed.<br/>If your flags are evaluated by the relay proxy, use `gofeatureflag_flag_variation_total{flag_name="new-checkout"}`. |
| **`state`**                              | Written by the relay proxy, do not write it yourself.                                                                                                                                                                                                                             |

A value of `0` is the same as no value: the default is used.

### `metrics`

| Field                            | Used by                | Description                                                                                                                                                                                                                        |
|----------------------------------|------------------------|------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| **`name`**                       | all                    | A unique name, used in the explanations.                                                                                                                                                                                           |
| **`type`**                       | all                    | `errors`: the share of failures must not increase.<br/>`latency`: the requests must not be slower.<br/>`conversion`: the share of conversions must not drop.                                                                       |
| **`total`**                      | `errors`, `conversion` | Selector of the counter of all the outcomes.                                                                                                                                                                                       |
| **`bad`**                        | `errors`               | Selector of the counter of the failures. They must also be counted in `total`.                                                                                                                                                      |
| **`converted`**                  | `conversion`           | Selector of the counter of the conversions.                                                                                                                                                                                        |
| **`histogram`**                  | `latency`              | Selector of the `_bucket` series of a histogram. Native histograms are not supported.                                                                                                                                              |
| **`label`**<br/>*(optional)*     | all, with Prometheus   | The label that contains the name of the variation.<br/>**Default: `variation`**                                                                                                                                                    |
| **`traces`**                     | all, with traces       | Reads the traces instead of Prometheus. It replaces `total`, `bad`, `converted`, `histogram` and `label`. [See below](#traces).                                                                                                     |
| **`tolerance`**<br/>*(optional)* | all                    | The relative degradation you accept: `0.5` accepts 50% more errors.<br/>**Default: `0.5` for `errors`, `0.2` for `latency`, `0.15` for `conversion`**                                                                               |
| **`minChange`**<br/>*(optional)* | `errors`, `latency`    | The smallest change that is worth a rollback. For `errors`, `0.005` ignores less than half a point of failures. For `latency` it is the share of requests that became slow.<br/>**Default: `0.005` for `errors`, `0.02` for `latency`** |
| **`delay`**<br/>*(optional)*     | `conversion`           | The time in which at least 9 conversions out of 10 are reported, ignored after each step. With Prometheus, it helps to tell lost conversions from late ones. If a job reports your conversions, add the time between two runs. Rather too long than too short. Leave it out if you do not know.<br/>**Default: `30s` is ignored after each step, and nothing is assumed about late conversions** |

### `traces`

| Field                            | Description                                                                                                                                                                            |
|----------------------------------|----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| **`service`**<br/>*(optional)*   | Only considers the spans of this service (`service.name`). Without `span`, the outcome is the first span of this service in the trace.                                                 |
| **`span`**<br/>*(optional)*      | The name of the span that is the outcome.<br/>**Default: the root span of the trace**                                                                                                  |
| **`converted`**                  | The name of the span, or of the span event, that is a conversion. Mandatory when `type` is `conversion`.                                                                               |

You can use Prometheus for some metrics and traces for others in the same release.

### Where you can use it
- `guardedRollout` works in the `defaultRule` and in the `targeting` rules. A targeting rule needs a unique `name`.
- It is not available inside a [`scheduledRollout`](./scheduled), and a scheduled step must not change the variation of the same rule.
- The flag file must be in YAML or in JSON. TOML is not supported.
- The rule must serve the old variation to everybody before the release. A `percentage` that gives another variation to some users is refused, because they would lose it.

Use the [linter](../../tooling/linter) or [`POST /admin/v1/flags/validate`](../../relay-proxy/advanced_usage#-validate-a-flag-file) to check your configuration. An unknown field is an error, so a typo is not ignored.

## How it decides
Both variations are always compared **at the same time**. If a database is slow for everybody, both are slow, and the new variation is not blamed for it.

**A rollback needs a proof.**
Every second, the relay proxy measures how unlikely the difference would be if the new variation was harmless. It rolls back when the chance to be wrong is below `falseRollback`. Checking every second does not increase this chance.
A big problem is proven in a few seconds, a small one needs more users.

**A step needs time and data.**
The percentage goes up when `stepDuration` is over, `minSamples` outcomes were seen, and nothing looks suspicious. When something looks suspicious but is not proven, the step waits longer.
Before each step a second, independent test compares the variations again. The percentage never goes up while the new variation looks worse. If it still looks worse after two more `stepDuration` for errors, or three `maxStepDuration` for latency and conversion, the release is rolled back. A difference that comes and goes gets twice this time. The wait is only in memory: a relay proxy that restarts begins it again, so frequent restarts can keep such a release at its percentage.

**The whole service is watched too.**
A new variation can hurt everybody, for example when it overloads a shared database. If the whole service degrades, the relay proxy withdraws the new variation for a moment (status `probing`). It rolls back if the problem stops without the new variation and comes back with it, often enough to rule out a coincidence such as a job that runs every 5 minutes. Otherwise the release continues when the incident is over. If the service needs more than 10 minutes to recover, the relay proxy may not see that the release was the cause.
Some services have short incidents all the time. The ones that start and end while nobody gets the new variation show what is usual for the service. Two are needed, a single outage before the release is not enough. Later incidents that are not much longer, deeper or more frequent do not stop the release for long, worse ones are checked like any other. If the release adds only a few incidents to those of the service, the relay proxy cannot tell them apart. A relay proxy that restarts has to learn this again.

**A few users can mislead.**
At a small percentage, two slow users are enough to make a good variation look slow. When a difference of latency or conversion is proven but not large, the relay proxy checks it before the rollback. It withdraws the new variation for a moment (status `probing`), or shows it once to a few more users, never more than twice the current percentage and never above 50%. For a moment, the percentage can be between two steps.
With traces, the relay proxy also compares the users and not only the requests, so it makes fewer mistakes than with Prometheus.

**Too few users to tell.**
With traces, a release can look worse and have too few users to prove it or to rule it out. It is then **held, without a time limit**: nobody else gets the new variation, which is withdrawn from time to time to compare the same users with and without it. `GET /admin/v1/guard/releases` says what it is waiting for. You can [stop or finish the release](#after-the-release) yourself at any moment.
The `reason` in the `state` of the file then ends with a mark such as `[in doubt: conversion]`. A relay proxy that restarts reads it and keeps holding the release, so do not edit it. If the traces stop saying who the users are for longer than `maxStepDuration`, the relay proxy compares the whole service with and without the new variation. If that is not enough, a person must decide.

**A silent variation is a problem.**
A variation that crashes may not report any error. If it stops reporting while the old one still does, it is rolled back.

| Status       | Description                                                                |
|--------------|----------------------------------------------------------------------------|
| `watching`   | Nobody gets the new variation yet, the telemetry must be healthy first.    |
| `ramping`    | The percentage of the current step is served.                              |
| `probing`    | The new variation is withdrawn to find out if it causes the problem.       |
| `rolledBack` | Finished. Everybody gets the old variation.                                |
| `completed`  | Finished. Everybody gets the new variation, without the holdback.          |

### After the release
A finished release does not move anymore, you can remove `guardedRollout` from the rule.

- **To start again after a fix**, remove `state`. If the release was completed, also set `variation` back to the old variation.
- **To take over during a release**, replace `progressiveRollout` with the `percentage` or the `variation` you want, and remove `guardedRollout`. The guard stops watching a rule that serves another `percentage`.
- **To stop a release yourself**, remove `guardedRollout` and `progressiveRollout`, and set the `variation` you want.

## When something fails

| What happens                                                    | What the release does                                                                                                                      |
|-----------------------------------------------------------------|--------------------------------------------------------------------------------------------------------------------------------------------|
| There is no telemetry at the start                              | It does not start. Nobody gets the new variation.                                                                                          |
| The service is already unhealthy at the start                   | It waits until the service is healthy.                                                                                                     |
| Prometheus or the traces stop during the release                | The percentage is held after `blindAfter`. It is rolled back after `rollbackWhenBlind`, if you set it.                                     |
| One metric cannot be read but the others can                    | The percentage does not move until every metric gives data again. A rollback is still possible with the others.                           |
| The relay proxy stops                                           | The flag stays on the last approved percentage. **Nobody watches the release** until a relay proxy with `guard` enabled runs again.         |
| The relay proxy restarts                                        | It resumes from the `state` of the file, and measures again. A doubt that is [written in the `reason`](#how-it-decides) is kept, any other suspicion is forgotten.                                                              |
| The flag file cannot be written                                 | The percentage does not move. A rollback is retried every second, but **the new variation is still served** until it is written.            |
| Somebody edits the file at the same time                        | The decision is applied to the new content. With the `file` retriever, an edit saved within the same microseconds as a decision can be lost. |
| Somebody changes `guardedRollout` during the release            | It continues from the same step with the new settings, and measures again.                                                                 |
| `guardedRollout` is invalid                                     | A release that did not start does not start. A release in progress stays on its percentage and can still be rolled back. The error is in the logs and in `GET /admin/v1/guard/releases`. |

## Where the flag file can be stored
The relay proxy needs the permission to **write** the flag file. A write is refused if the file changed since it was read, so no edit is lost.

| Retriever                                                                                  | What is needed                                                                                                                                                  |
|--------------------------------------------------------------------------------------------|-----------------------------------------------------------------------------------------------------------------------------------------------------------------|
| [`file`](../../integrations/store-flags-configuration/file)                                | Write access to the file. If possible also to its directory, so that the file is replaced in one operation.                                                     |
| [`s3`](../../integrations/store-flags-configuration/aws-s3)                                | `s3:GetObject` and `s3:PutObject` on the object. `item` must be set, a folder is not supported.                                                                 |
| [`googleStorage`](../../integrations/store-flags-configuration/google-cloud-storage)       | `storage.objects.get`, `storage.objects.create` and `storage.objects.delete` on the object.                                                                     |
| [`configmap`](../../integrations/store-flags-configuration/kubernetes-configmap)           | The verbs `get` and `update` on the ConfigMap.                                                                                                                 |
| [`github`](../../integrations/store-flags-configuration/github)                            | A token with the permission to write the contents of the repository, on a branch that accepts direct commits. Each decision is a commit that explains it.       |

The other retrievers are read-only for the guarded rollouts. The relay proxy logs a warning at startup, and their flags work as before.

:::warning
If a GitOps tool deploys your flag file, it can revert what the relay proxy writes. Store the file in the `github` retriever, or exclude it from the synchronization.
:::

## Use several relay proxies
Every relay proxy can have `guard` enabled. They share the `state` of the flag file: the first one that writes a decision wins, and the others follow it.

The other relay proxies see a new percentage after their [`pollingInterval`](../../relay-proxy/configure-relay-proxy#pollinginterval), which is one minute by default. For a rollback in seconds, choose one of these:
- set a short `pollingInterval`,
- list the other relay proxies in [`guard.peers`](../../relay-proxy/configure-relay-proxy#guardpeers), they are asked to refresh their flags after each decision. This is not available with [flag sets](../../concepts/flagset).

If you use **traces**, all the spans must be sent to the same relay proxy. Enable `guard` on this one only.

The SDKs that evaluate the flags in your application also have a polling interval. They follow a rollback only after it.

## Limits
- **Slow telemetry.** The time between two scrapes delays everything. With a `scrape_interval` of one minute, each step and each rollback takes minutes longer.
- **Trusted traces.** Whoever can send traces to `POST /v1/traces` can cause or hide a rollback. With several [flag sets](../../concepts/flagset), the traces count for the flag set of the API key that sends them. Do not use an evaluation key that is visible in a browser or in a mobile application.
- **Few users.** With little traffic, only big problems can be proven. A step that has not enough outcomes waits until `maxStepDuration`, then continues. A step above 10% never ends without at least one outcome of the new variation.
- **Counters or traces.** A counter does not say if 20 failures come from 20 users or from one. The relay proxy is more careful with Prometheus, but one very active user who always fails can still cause a wrong rollback. Prefer traces when you can: a user is counted once, there are fewer wrong rollbacks.
- **Conversion is slow.** Users need minutes to convert and a drop is small compared to normal variations. Use longer steps, set [`delay`](#metrics) if you know it, and always add an `errors` metric.
- **Late conversions need traces.** When users convert long after their visit, counters cannot tell a lost conversion from a late one: the relay proxy then misses most losses rather than undo a good release. With traces it compares what the same users do after each step. Conversions of users without an identity are not compared when the others have one. The same is true when a job reports many conversions together: each run counts as one piece of evidence, so a loss is mostly not proven with counters.
- **Conversion needs many conversions.** As a rough estimate, to prove a drop each variation needs about 20 conversions if all of them are lost, 150 for a drop of 50%, 450 for 30% and 2,000 for 15%. It needs more when your users are very different from each other. With fewer conversions, a harmful release can reach 100%.
- **Small differences.** A degradation below `tolerance` or `minChange` is accepted. Check your dashboards after the release.
- **Correct labels.** If the label contains something else than the name of the variation, there is no telemetry for the release and it does not start.
- **Configuration changes.** The retrievers and the flag sets are read when the relay proxy starts. Restart it if you add a flag set that uses guarded rollouts.

## Example
You can find a complete configuration in [`examples/guarded_rollout`](https://github.com/thomaspoignant/go-feature-flag/tree/main/examples/guarded_rollout).
