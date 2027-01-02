# 👀 Observability

## Overview[​](#overview "Direct link to Overview")

Observability is crucial to know how your applications are working. And this is probably something you want to have for your feature flag solution as well. This is why GO Feature Flag relay-proxy offers out of the box some ways of monitor what is happening.

## Logging[​](#logging "Direct link to Logging")

GO Feature Flag relay proxy is using [Zap](https://pkg.go.dev/go.uber.org/zap) as the logging library.

By default, the relay proxy is logging to the standard output with a JSON format in level `INFO`.

You can change the log level by setting the `logLevel` in your configuration file and you can choose the log format by setting the `logFormat` options.

goff-proxy.yaml

```
#...

logLevel: ERROR

logFormat: json

#...
```

| Field name | Mandatory | Type   | Default    | Description                                                                                                                                                                                                                       |
| ---------- | --------- | ------ | ---------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| logLevel   | **        | string | **`INFO`** | The log level to use for the relay proxy.<br />Available values are `ERROR`, `WARN`, `INFO`, `DEBUG`.                                                                                                                             |
| logFormat  | **        | string | **`json`** | The format to use for structured logs from the relay proxy.<br />Valid values are `json` and `logfmt`.- **json**: Will output the logs in `JSON` format (default).<br />- **logfmt**: Will output the log as text in the console. |

## Tracing[​](#tracing "Direct link to Tracing")

The relay proxy will attempt to send traces to an OpenTelemetry collector or compatible agent if an OpenTelemetry exporter endpoint is configured.

To set the endpoint, set the `OTEL_EXPORTER_OTLP_ENDPOINT` environment variable or set `otel.exporter.otlp.endpoint` in the configuration file.

* Environment variable
* Configuration file

```
export OTEL_EXPORTER_OTLP_ENDPOINT=http://localhost:4317
```

goff-proxy.yaml

```
# ...

otel:

  exporter:

    otlp:

      endpoint: "http://localhost:4317"
```

See [the OpenTelemetry documentation](https://opentelemetry.io/docs/specs/otel/configuration/sdk-environment-variables/) for more information.

All your requests will be traced and sent to the collector with the service name **`go-feature-flag`**.

note

If you want to try the OpenTelemetry integration locally, follow this [example](https://github.com/thomaspoignant/go-feature-flag/tree/main/cmd/relayproxy/testdata/opentelemetry) to set up Jaeger and see your traces.

***

## Monitoring[​](#monitoring "Direct link to Monitoring")

The **relay proxy** offers some endpoints for you to be able to see how it behaves.

### `/health`[​](#health "Direct link to health")

Making a **GET** request to the URL path `/health` will tell you if the relay proxy is ready to serve traffic.

This is useful especially for loadbalancer to know that they can send traffic to the service.

### `/info`[​](#info "Direct link to info")

Making a **GET** request to the URL path `/info` will give you information about the actual state of the relay proxy.

### `/metrics`[​](#metrics "Direct link to metrics")

`GET /metrics` exposes relay proxy metrics in Prometheus format. Each relay proxy instance serves up to **40 concurrent scrapes**, whether you use the API port or a dedicated monitoring port. Additional requests receive `503 Service Unavailable` until a scrape finishes. If you see repeated 503 responses, stagger your scrapes.

note

The relay proxy supports [Prometheus native histograms](https://prometheus.io/docs/specs/native_histograms/) for improved latency distribution precision. When scraping with Prometheus (especially using protobuf format), histogram metrics will include both classic bucket data and native histogram data for higher-fidelity percentile calculations. Classic histogram buckets are preserved for backward compatibility.

#### HTTP request labels[​](#http-request-labels "Direct link to HTTP request labels")

To limit the number of time series, the relay proxy restricts the label values on `gofeatureflag_requests_total` and the histograms for request duration, request size and response size.

| Label    | Value                                                                                                                        |
| -------- | ---------------------------------------------------------------------------------------------------------------------------- |
| `host`   | Always empty (`host=""`). The relay proxy omits the request's `Host` header from metrics.                                    |
| `url`    | The route template, such as `/v1/feature/:flagKey/eval`. Requests that match no route share `url=""`.                        |
| `method` | `GET`, `HEAD`, `POST`, `PUT`, `PATCH`, `DELETE`, `CONNECT`, `OPTIONS` or `TRACE`. All other methods share `method="_OTHER"`. |

If a dashboard or alert filters on a specific `host`, that filter will no longer match. Use the Prometheus `instance` label to distinguish relay proxy instances.

#### Loaded flags[​](#loaded-flags "Direct link to Loaded flags")

The gauge `gofeatureflag_flag_loaded` exposes one series per flag currently loaded in the relay proxy cache, with the labels `flagset`, `flag_name` and `disabled`. It is computed from the cache on every scrape, so a deleted flag disappears on the next scrape after the cache refresh. The `disabled` label reflects the effective state at scrape time, including due `scheduledRollout` steps and ended `experimentation` windows.

A flag with a [`dependsOn`](https://gofeatureflag.org/docs/configure_flag/flag-dependencies.md) is reported as disabled only when it is off for every user: one of its parents is missing, disabled, or always serves another variation. If the variation of a parent depends on the user (targeting rules or percentages), the flag is reported as enabled.

```
# all flags currently served, per flagset

sum by (flagset) (gofeatureflag_flag_loaded)



# flags loaded but disabled

gofeatureflag_flag_loaded{disabled="true"}
```

***

## Use specific port for the monitoring[​](#use-specific-port-for-the-monitoring "Direct link to Use specific port for the monitoring")

You can configure a different port for the monitoring endpoints.<br /><!-- -->This is useful if you want to expose the monitoring endpoints on a different port than the main service.

goff-proxy.yaml

```
# ...

server:

  monitoringPort: 1032 # only the monitoring endpoints will be exposed on this port

# ...
```

note

By default the monitoring endpoints are exposed on the same port as the main service.
