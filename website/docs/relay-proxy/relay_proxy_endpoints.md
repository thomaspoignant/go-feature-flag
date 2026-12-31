---
sidebar_position: 60
description: Description of the available endpoints in the relay proxy.
---

# 🌐 API endpoints

## Overview
The relay-proxy is providing a list of REST endpoints to interact with GO Feature Flag.

Since we are evolving the relay proxy, the list of endpoints can change, and we recommend checking the [**OpenAPI documentation**](https://github.com/thomaspoignant/go-feature-flag/blob/main/cmd/relayproxy/docs/swagger.json) to have the most updated list of endpoints.

### Swagger
The relay proxy can expose a [swagger UI](https://swagger.io/tools/swagger-ui/) to test your REST endpoints.

This swagger UI is available at the `/swagger/` endpoint and will show all the available endpoints and the parameters needed.

:::info
By default, this endpoint is not exposed, you need to have this configuration in your **relay proxy** configuration file:

```yaml title="goff-proxy.yaml"
# ...
enableSwagger: true
host: my-proxy-domain.com # the DNS to access the proxy
```

When enabled, you can go to the `/swagger/` endpoint with your browser, and you will have access to the Swagger UI for the relay proxy. 
:::

## [OpenAPI documentation](/API_relayproxy)

If you don't want to install the relay proxy to check the endpoints, you can go to this [**OpenAPI documentation**](/API_relayproxy) directly.

## Flag change streams

The relay proxy can push a message to your application each time the flag configuration changes.

| Transport | Endpoint                        | Notes                                                       |
|-----------|---------------------------------|-------------------------------------------------------------|
| WebSocket | `/stream/v1/ws/flag/change`     | Receives the diff of the changed flags.                     |
| WebSocket | `/ws/v1/flag/change`            | **Deprecated** alias of `/stream/v1/ws/flag/change`.        |
| SSE       | `/stream/v1/sse/flag/change`    | Receives a `refetchEvaluation` event (OFREP ADR-0008).      |

The API key is passed with the `apiKey` query parameter, for example `ws://localhost:1031/stream/v1/ws/flag/change?apiKey=<your-api-key>`.

When a flag changes, the WebSocket message also lists the flags that [depend on it](../configure_flag/flag-dependencies.md) in `updated`, because their value can change too.
If only the parent changed, the `old_value` and `new_value` of these flags are identical.

### Streams with flag sets

When the relay proxy runs with [flag sets](../concepts/flagset.mdx), each stream is scoped to a single flag set:

- The connection only receives the changes of the flag set associated to its API key.
- The API key **must be associated to a flag set**. A missing or unknown key is rejected with `401`, and a valid key that is not associated to any flag set (for example a key from `authorizedKeys`) is rejected with `400`, before the WebSocket upgrade.
- To watch several flag sets, open **one connection per flag set**, each with an API key of that flag set.

:::warning
Older versions of the relay proxy sent the changes of every flag set to every WebSocket client. If you relied on this behavior, open one connection per flag set.
If you still use the deprecated `/ws/v1/flag/change` endpoint, it follows the same rules; migrate to `/stream/v1/ws/flag/change` when you update your clients.
:::

Without flag sets, nothing changes: every connection receives all flag changes.

## Guarded rollouts

These endpoints are available when [`guard.enabled`](./configure-relay-proxy#guardenabled) is `true`. They return a `404` otherwise.

### `GET /admin/v1/guard/releases`
Lists the [guarded rollouts](../configure_flag/rollout-strategies/guarded) watched by this relay proxy. It requires an [admin API key](./configure-relay-proxy#authorizedkeysadmin).

```shell
curl -H "X-API-Key: my-admin-key" http://localhost:1031/admin/v1/guard/releases
```

```json
{
  "releases": [
    {
      "flagset": "default",
      "flag": "new-checkout",
      "from": "old",
      "to": "new",
      "state": {
        "status": "ramping",
        "step": 1,
        "percentage": 5,
        "started": "2026-03-02T10:00:30Z",
        "since": "2026-03-02T10:05:30Z",
        "reason": "no harm in 412 outcomes at 1%"
      },
      "waiting": "observing the step",
      "evidence": [
        {
          "metric": "checkout errors",
          "kind": "errors",
          "detail": "failures",
          "since": "2026-03-02T10:06:12Z",
          "counts": { "controlTotal": 950, "controlBad": 5, "treatmentTotal": 50, "treatmentBad": 1 },
          "oneIn": 0.4
        }
      ]
    }
  ]
}
```

| Field      | Description                                                                                                                                                            |
|------------|------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| `rule`     | The name of the targeting rule. It is missing for the default rule.                                                                                                    |
| `state`    | What is written in the flag file.                                                                                                                                      |
| `waiting`  | Why the percentage does not move.                                                                                                                                      |
| `evidence` | The strongest sign of harm of each metric. `control` is the old variation and `treatment` the new one. `oneIn: 2000` means that a harmless release shows this 1 time out of 2000 at most. |
| `error`    | Why the release cannot be watched, or the last error while reading the telemetry or writing the file.                                                                  |
| `history`  | The last decisions made by this relay proxy since it started, 50 at most.                                                                                              |

### `POST /v1/traces`
Receives OpenTelemetry traces with OTLP/HTTP, in protobuf or in JSON, compressed with gzip or not. OTLP/gRPC is not supported.

It is available when [`guard.traces`](./configure-relay-proxy#guardtraces) is enabled, and uses the same [API keys](./configure-relay-proxy#authorizedkeysevaluation) as the evaluation endpoints.
The body is limited to 8 MiB. The traces are only used by the guarded rollouts, the relay proxy does not store or forward them.
