# Guarded rollouts, live

A small shop made of real processes, with faults that only exist in the new variation, to compare in real time:

- `guard`: a guarded rollout, run by two relay proxies that share the flag file;
- `clock`: the `progressiveRollout` of today, which only depends on the time;
- `alert`: the same clock-only release, with an alert (more than 5% of failed checkouts for 60 s) and a person who reverts
  5 minutes later. It is **computed** from the clock-only release, nobody waits for it: what happens after its end is
  projected from its last 15 seconds.

```
load ─► gateway ─► catalog
           │  evaluates new-checkout (OFREP or Go module)
           ├─ old ─► checkout ─────┬─► inventory
           └─ new ─► new-checkout ─┴─► payment
```

Every service has Prometheus metrics with a `variation` label, and OpenTelemetry traces with the
`feature_flag.evaluation` event of the gateway. The gateway also writes `truth.jsonl`: for each checkout, the variation
and whether the fault really hit it. The results come from this log, not from the telemetry that the guard reads.

## Run it

Linux, Go, and Docker (only to extract the Prometheus binary; `-prometheus` gives another one). From this directory:

```shell
go run . suite                              # 10 releases, guarded and not
go run . suite -policies guard -traces      # the guard reads the traces instead of Prometheus
go run . suite -eval inprocess              # the gateway evaluates the flag with the Go module
go run . suite -scenarios list.json -quiet  # only print the aggregates
go run . chaos                              # break Prometheus, the relay proxies, the network and the flag file
```

A release lasts from 1 minute to 3 and a half (`-max`), and `-parallel` of them run at the same time (6 by default).
With `-parallel 10`, the 10 guarded releases of the development list took about 4 minutes on 4 busy cores, and 5 minutes
with the clock-only ones. `-out` is where the logs, the flag files, the evidence of each decision and `results.json` are
written. `-h` lists the other flags.

The machine is part of the experiment: when it lacks CPU, every service gets slower at once, which is an incident for the
guard. Lower `-parallel` or the `rps` if the healthy release is held.

## Scenarios

`scenarios-dev.json` is a list of:

| Field | |
|---|---|
| `kind` | `error`, `latency`, `hang`, `crash`, `conversion`, `dependency` (the payment fails for the new code), `shared` (the new code exhausts a pool used by both) or `none` |
| `size` | probability that an affected request suffers, or the multiplier of the duration for `latency` |
| `share` | share of the users who are affected |
| `onset`, `ramp` | seconds since the first request of the new variation, and seconds to reach the full size |
| `rps`, `swing` | checkouts per second, and amplitude of the traffic over a minute |
| `both` | an incident of both variations, which the release does not cause |

## What the columns mean

- **harm**: from the first to the last request that suffered from the fault.
- **decided after**: from the first harmed request to the rollback in the flag file. For `alert`, to the alert.
- **in 10 minutes**: harmed requests 10 minutes after the start. When nothing stopped the harm, it is projected.

## Chaos

Each experiment checks every request against the successive contents of the flag file: a user who got the new variation
must have been given it by the file. The percentage must not climb while nobody can see, the evaluation must keep
answering, and a fault must be caught by what is left. The lock experiment holds the lock of the flag file from the
runner, like a relay proxy that would be frozen in the middle of a write.
