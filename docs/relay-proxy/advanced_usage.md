# ‼️ Advanced usage

## Manually trigger retrievers and refresh the internal flag cache[​](#manually-trigger-retrievers-and-refresh-the-internal-flag-cache "Direct link to Manually trigger retrievers and refresh the internal flag cache")

By default, the retrievers are called regularly to refresh the configuration based on the polling interval.

But there are use cases where you want to refresh the configuration explicitly *(for example, during the CI process after you have changed your configuration file)*.

To do so you can call the `/admin/v1/retriever/refresh` endpoint with a POST request. It will force the retrievers to be called and update the internal cache.

```
curl -X 'POST' \

  'http://<your_domain>:1031/admin/v1/retriever/refresh' \

  -H 'accept: application/json' \

  -H 'X-API-Key: <your_admin_api_key>' \

  -d ''
```

note

This endpoint must be called with an **admin token**. Authorized keys should be configured in the relay-proxy configuration file under the key **`authorizedKeys.admin`**.

goff-proxy.yaml

```
# ...

authorizedKeys:

  admin:

    - "YOUR_API_KEY"
```

## ✅ Validate a flag file[​](#-validate-a-flag-file "Direct link to ✅ Validate a flag file")

Before deploying a flag file you can ask the relay proxy to validate it with a POST request to `/admin/v1/flags/validate`. The validation uses the same rules as the `goff lint` command, and it has no side effect: the flags served by the relay proxy are never modified.

The body of the request is the flag file, and the `Content-Type` header selects its format: `application/json`, `application/yaml` (also `application/x-yaml` and `text/yaml`) or `application/toml`. The size of the body is limited per format: by default 1 MiB for JSON, 64 KiB for YAML and TOML. The limits are configurable with the [`endpoints.validateFlags`](https://gofeatureflag.org/docs/relay-proxy/configure-relay-proxy.md#endpoints) options (`maxJSONBodySize`, `maxYAMLBodySize` and `maxTOMLBodySize`), as a number of bytes or a string like `1MiB`. Raising the YAML and TOML limits makes the parsing more expensive (the cost grows quadratically with the size of the body, tracked in [#6439](https://github.com/thomaspoignant/go-feature-flag/issues/6439)). An empty body, `null` or `{}` is accepted and returns `200` with `valid: true` and no flag *(an empty JSON body is a syntax error and returns `400`)*.

```
curl -X 'POST' \

  'http://<your_domain>:1031/admin/v1/flags/validate' \

  -H 'Content-Type: application/yaml' \

  -H 'X-API-Key: <your_admin_api_key>' \

  --data-binary @flags.yaml
```

Response (422)

```
{

  "version": "v1.0.0",

  "valid": false,

  "errors": [{ "flag": "my-flag", "message": "missing default rule" }]

}
```

| Status | Meaning                                                      |
| ------ | ------------------------------------------------------------ |
| `200`  | All the flags are valid.                                     |
| `422`  | At least one flag is invalid, see `errors` (sorted by flag). |
| `400`  | The body can't be parsed.                                    |
| `413`  | The body is larger than the limit of its format.             |
| `415`  | The `Content-Type` header is missing or unsupported.         |

The validation behaves like the `goff lint` command, so it has the same known gaps:

* The steps of a `scheduledRollout` are not validated.
* Unknown or misspelled fields are ignored.
* A file that can be read but has wrongly typed fields returns `400` with a parse error, not `422`.

As for the other admin endpoints, an **admin token** is required.

## 🔒 FIPS 140-3 mode[​](#-fips-140-3-mode "Direct link to 🔒 FIPS 140-3 mode")

GO Feature Flag publishes **FIPS 140-3 validated** builds of the relay proxy so it can be deployed inside FedRAMP-authorized boundaries that require FIPS 140 validated cryptography (controls **SC-13** / **SC-8**).

The FIPS builds are produced with Go's native FIPS mode (`GOFIPS140`, available since Go 1.24) backed by the [Go Cryptographic Module](https://go.dev/doc/security/fips140), which goes through the CMVP validation process. Building with `GOFIPS140=v1.0.0` bakes a default `GODEBUG=fips140=on` into the binary, so the FIPS image runs in FIPS mode out of the box — no extra runtime configuration is required.

The exact module version pinned by the project lives in the [`.fips-version`](https://github.com/thomaspoignant/go-feature-flag/blob/main/.fips-version) file at the repo root; both the Makefile target and GoReleaser read from it.

Scope

**Inbound TLS is out of scope.** The relay proxy serves plain HTTP and expects TLS to be terminated at the ingress / service mesh, so north-south FIPS-validated TLS is handled by your authorized infrastructure.

The FIPS build matters for the proxy's **outbound** crypto: pulling flag configuration over HTTPS, webhook notifiers, and OTLP export.

### Pulling the FIPS image[​](#pulling-the-fips-image "Direct link to Pulling the FIPS image")

FIPS images are published to the same `gofeatureflag/go-feature-flag` repository, with a `-fips` tag suffix.

```
# Latest FIPS build

docker pull gofeatureflag/go-feature-flag:fips



# Pinned to a specific version

docker pull gofeatureflag/go-feature-flag:v1.2.3-fips
```

These tags are mirrored to the GitHub Container Registry under `ghcr.io/go-feature-flag/go-feature-flag` if Docker Hub is not reachable from your infrastructure, for the releases after `v1.55.1`.

Available platforms: `linux/amd64` and `linux/arm64`.

FIPS binaries are also attached to every [GitHub Release](https://github.com/thomaspoignant/go-feature-flag/releases) as `go-feature-flag-fips_<version>_Linux_x86_64` / `..._arm64` archives.

### Building from source[​](#building-from-source "Direct link to Building from source")

```
make build-relayproxy-fips
```

This produces `out/bin/relayproxy-fips`, built with `GOFIPS140=v1.0.0`.

### Verifying FIPS mode[​](#verifying-fips-mode "Direct link to Verifying FIPS mode")

**At build level** — confirm the binary was compiled against the Go Cryptographic Module:

```
go version -m ./out/bin/relayproxy-fips | grep GOFIPS140

# build	GOFIPS140=v1.0.0-<commit>
```

The Go toolchain appends the module's commit hash (e.g. `v1.0.0-c2097c7c`), so the presence of a `GOFIPS140` build setting is what confirms the FIPS module was linked.

**At runtime** — on startup the relay proxy logs whether FIPS crypto is active:

```
{"level":"info","msg":"crypto mode","fips140":true}
```

A standard (non-FIPS) build logs `"fips140":false`.

**Strict enforcement (optional)** — run with `GODEBUG=fips140=only` to make the process fail if any non-FIPS-approved cryptographic algorithm is used:

```
GODEBUG=fips140=only ./out/bin/relayproxy-fips --config=/goff/config.yaml
```

### Recommended hardening for FedRAMP deployments (Helm)[​](#recommended-hardening-for-fedramp-deployments-helm "Direct link to Recommended hardening for FedRAMP deployments (Helm)")

If you deploy the relay proxy with our [Helm chart](https://gofeatureflag.org/docs/relay-proxy/deployment/helm.md), the FIPS build covers cryptography but a hardened deployment should also tighten the container's runtime security context. Set `nonRoot.enabled` to run the proxy as the distroless `nonroot` user (uid/gid 65532) with privilege escalation disabled, all capabilities dropped and the `RuntimeDefault` seccomp profile. For FedRAMP-style boundaries we recommend also making the root filesystem read-only:

```
# values.yaml (Helm)

nonRoot:

  enabled: true

securityContext:

  readOnlyRootFilesystem: true
```

Leave `readOnlyRootFilesystem` off if you use the file exporter or `persistentFlagConfigurationFile`: both write to the container filesystem. Combine this with your platform's pod security standards as appropriate.
