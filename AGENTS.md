# AGENTS.md - GO Feature Flag Codebase Guide

Essential information for AI agents and developers working with the GO Feature Flag codebase.

> **💡 Important**: The **Makefile is the easiest way to interact with this repository**. Use `make help` to see all commands.

**Most Common Commands:**
```bash
make workspace-init  # Initialize Go workspace (required for monorepo)
make vendor          # Vendor dependencies
make test            # Run all tests
make build           # Build all binaries
make lint            # Run linter
make watch-doc       # Start documentation server
make help            # Show all available commands
```

## 🎯 Project Overview

**GO Feature Flag** is a lightweight, open-source feature flagging solution written in Go. This repository is a **monorepo** using Go workspaces.

**Key Features:**
- Feature flag implementation with OpenFeature standard support
- Multiple storage backends (S3, HTTP, Kubernetes, MongoDB, Redis, GCS, Azure, PostgreSQL, etc.)
- Complex rollout strategies (A/B testing, progressive, scheduled)
- Data export, notification, and tracking systems

## 🏗️ Architecture

```
OpenFeature SDKs → Relay Proxy (cmd/relayproxy/) → GO Module (ffclient)
                                                         ↓
                    Retriever Manager → Cache Manager → Notifier Service / Exporter Manager
```

**Data Flow:** Retrievers fetch configs → Cache stores flags → Change detection triggers Notifiers → Evaluation generates Events → Exporters send data

**Key Components:**
- **`ffclient` (root package)**: Core Go module for direct integration (root `.go` files are `package ffclient`)
- **`cmd/relayproxy/`**: HTTP API server (uses Echo + Zap logging)
- **`retriever/`**: Flag configuration sources (File, HTTP, S3, K8s, MongoDB, Redis, GitHub, GitLab, Bitbucket, PostgreSQL, Azure Blob Storage, GCS)
- **`exporter/`**: Data export destinations (S3, File, Kafka, Kinesis, Webhook, GCS, Pub/Sub, SQS, Azure, Logs, OpenTelemetry)
- **`notifier/`**: Change notifications (Slack, Webhook, Discord, Microsoft Teams, Logs)
- **`modules/core`**: Core logic module used by OpenFeature providers and WASM

## 📁 Directory Structure

**Root Level:**
- Root `.go` files: Core `ffclient` package (`variation.go`, `feature_flag.go`, `config.go`, `tracking.go`, `variation_all_flags.go`, `config_exporter.go`)
- `cmd/`: Applications (relayproxy, cli, lint, jsonschema-generator, wasm)
- `retriever/`, `exporter/`, `notifier/`: Integration packages
- `modules/`: Separate Go modules (`core` only)
- `internal/`: Internal packages (cache, notification, signer)
- `ffcontext/`: Evaluation context package
- `flagstate/`: Flag states returned by bulk evaluation (`AllFlagsState`, `GetFlagStates`)
- `ffuser/`: User context (legacy)
- `model/`: DTO models
- `cmdhelpers/`: Shared CLI helpers (errors, retriever config)
- `utils/`: Utilities (fflog, string helpers, constants)
- `openfeature/providers/`: In-repo providers (Kotlin, Python, PHP, Ruby, Swift)
- `openfeature/provider_tests/`: Integration tests for providers (Go, JS, Java, .NET)
- `testutils/`, `testdata/`, `examples/`, `website/`

**Key Files:**
- `variation.go`: Flag evaluation methods
- `variation_all_flags.go`: Bulk evaluation of all flags
- `feature_flag.go`: Core logic and initialization
- `config.go`: Configuration structure
- `config_exporter.go`: Exporter configuration
- `tracking.go`: Tracking/experimentation support
- `Makefile`: Primary interface (use `make help`)

## 🔑 Key Concepts

**Flag Evaluation Flow:**
1. Init → Retrievers fetch configs → Cache stores → Polling refreshes
2. Change detection → Notifiers triggered → Evaluation → Events exported

**Flag Format:** YAML/JSON/TOML with variations, targeting rules, and defaultRule

**Evaluation Context:** Targeting key (required), custom attributes, optional bucketing key

**Interfaces:**
- `Retriever`: `Retrieve(ctx context.Context) ([]byte, error)`
- `Exporter`: `Export(context.Context, *fflog.FFLogger, []ExportableEvent) error` + `IsBulk() bool`
- `Notifier`: `Notify(cache DiffCache) error`

## 🛠️ Common Tasks

**Adding Retriever/Exporter/Notifier:**
1. Create package in respective directory
2. Implement interface
3. Add config struct
4. Register in manager
5. Add table-driven tests
6. Update docs

**OpenFeature Providers:**
- Most providers in OpenFeature contrib repos (Go, JS, Java, .NET)
- In this repo: Kotlin (`kotlin-provider/`), Python (`python-provider/`), PHP (`php-provider/`), Ruby (`ruby-provider/`), Swift (`swift-provider/`)
- Providers use `modules/core` for evaluation logic

**Modules (`modules/core`):**
- Core logic separated for reuse by OpenFeature providers and WASM module
- `modules/core`: Flag structures, context, models, utilities
- Allows independent versioning and smaller dependency trees

**PR Policy:** Must use `.github/PULL_REQUEST_TEMPLATE.md`. Fill all sections, link issues, complete checklist, include tests. PR titles should use a semantic commit prefix.

## 🧪 Testing

**Style:** Table-driven tests (test array style) - standard Go pattern

```go
func TestFunction(t *testing.T) {
    tests := []struct {
        name    string
        args    args
        want    expectedType
        wantErr assert.ErrorAssertionFunc
    }{...}
    for _, tt := range tests {
        t.Run(tt.name, func(t *testing.T) {
            // test logic with assert.Equal, assert.NoError, etc.
        })
    }
}
```

**Commands:** `make test`, `make coverage`, `make bench`, `make provider-tests`
**Coverage:** Aim for 90%+, use `testify/assert`, mock external deps
**Single test:** `cd` into the module that owns the package (`./`, `modules/core`, `cmd/wasm`) and run `go test -race -run 'TestName/subtest' ./path/to/pkg/`. Tests behind `//go:build docker` use Testcontainers: they need `-tags=docker` and a running Docker daemon.

## 📝 Code Patterns

**Initialization:**
```go
ffclient.Init(ffclient.Config{
    PollingInterval: 3 * time.Second,
    Retriever: &httpretriever.Retriever{URL: "..."},
})
defer ffclient.Close()
```

**Evaluation:**
```go
user := ffcontext.NewEvaluationContext("user-key")
value, _ := ffclient.BoolVariation("flag-name", user, false)
```

**Logging:**
- **Go Module**: Uses `slog` (`utils/fflog/`) - structured logging
- **Relay Proxy**: Uses Echo + Zap (`cmd/relayproxy/log/`, `api/middleware/zap.go`) - request logging

**Error Handling:** Always return errors, never panic. Use default values on failure.

## 🚀 Development Workflow

> **💡 Use Makefile for all tasks** - `make help` shows all commands

**Setup:**
```bash
make workspace-init  # Initialize Go workspace (monorepo requirement)
make vendor          # Vendor dependencies
pre-commit install   # Install pre-commit hooks
```

**Multi-module gotchas:**
- CI sets `GOWORK=off`, so the root module builds against the **published** `modules/core` version pinned in the root `go.mod`, not the working copy. A change spanning both modules passes locally and fails in CI until `modules/core` is released and the root `go.mod` is bumped.
- `modules/core` and `cmd/wasm` stay on `go 1.25` so they build with TinyGo (the root module is on 1.26). `go work sync` (run by `make workspace-init`, and by `make tidy`/`make vendor` outside CI) bumps their `go` directive and some dependencies. Undo only those edits, keeping `go.work`: on a clean working tree, `git checkout -- go.mod go.sum modules/core/go.mod modules/core/go.sum cmd/wasm/go.mod cmd/wasm/go.sum`; if you have your own dependency changes, review `git diff` on those files and revert just the sync's edits.

**Common Commands:**
- **Build:** `make build`, `make build-relayproxy`, `make build-cli`, `make build-wasm`, `make build-wasi`, `make build-jsonschema-generator`, `make build-modules`
- **Dev:** `make watch-relayproxy`, `make watch-doc`, `make serve-doc`
- **Test:** `make test`, `make coverage`, `make bench`, `make provider-tests`
- **Quality:** `make lint`, `make tidy`, `make vendor`
- **Utils:** `make clean`, `make swagger`, `make generate-helm-docs`, `make bump-wasm-contrib`

**Code Quality:**
- Use `make lint` (golangci-lint)
- Write table-driven tests
- Update docs for user-facing changes

## 🔍 Code Navigation

**Flag Evaluation:** `variation.go` → `feature_flag.go` → `internal/cache/` → `flagstate/`
**API Endpoints:** `cmd/relayproxy/api/routes_*.go` → `controller/` → `model/`
**Configuration:** `config.go` (ffclient), `cmd/relayproxy/config/config.go` (relay proxy)
**Flag Format:** `.schema/flag-schema.json`, `testdata/flag-config.*`, https://gofeatureflag.org/docs

## 🔗 Important Files

- **`Makefile`**: Primary interface - `make help` for commands
- **`go.mod`**: Dependencies (monorepo with `modules/core`, `cmd/wasm`)
- **`.golangci.yml`**: Linter config
- **`CONTRIBUTING.md`**: Contribution guidelines
- **`.github/PULL_REQUEST_TEMPLATE.md`**: PR template (required)

## 🌐 External Dependencies

**Key Libraries:** Echo (HTTP), Koanf (config), OpenTelemetry (observability), Prometheus (metrics), Testcontainers (integration tests)

**Monorepo Modules (Go workspace):**
- Main module (root): Core `ffclient` library
- `modules/core`: Core data structures (used by providers/WASM/relayproxy)
- `cmd/wasm`: WebAssembly/WASI evaluation

## 📚 Resources

- **Documentation**: https://gofeatureflag.org/docs
- **Examples**: `examples/` directory
- **API Docs**: `cmd/relayproxy/docs/`
- **OpenFeature**: https://openfeature.dev

## 🎯 Quick Reference

**Entry Points:** `ffclient.Init()`, `cmd/relayproxy/main.go`, `cmd/cli/main.go`
**Interfaces:** `Retriever`, `Exporter`, `Notifier`, `Cache`
**Config:** YAML/JSON/TOML flags, `ffclient.Config`, `cmd/relayproxy/config/config.go`

## ⚠️ What Agents Must NEVER Do

**Critical Rules:**
- **Never commit secrets** - No API keys, passwords, tokens, or credentials in code or config files
- **Ask before adding dependencies** - Always request approval before adding new packages to `go.mod`
- **Don't touch vendor directories** - Never modify `vendor/` directory directly (use `make vendor` instead)
- **Don't modify `go.work` manually** - Use `make workspace-init` for workspace setup
- **Don't force push to main/master** - Always work on feature branches
---

**Note**: This is a living document. Update as the codebase evolves!
