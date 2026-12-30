GOCMD=go
TINYGOCMD=tinygo
DOCKERCMD=docker
GOTEST=$(GOCMD) test
GOVET=$(GOCMD) vet
ALL_GO_MOD_DIRS := ./modules/core ./cmd/wasm ./

# The custom target files (cmd/wasm/targets/) raise the wasm shadow stack from
# the 64KB wasm-ld default to 1MB (`-z stack-size=`). The 64KB stack could be
# overflowed by recursive JSON decoding or targeting-query parsing on realistic
# flag configurations, trapping and permanently poisoning the instance
# (issue #5651). Note: TinyGo's -stack-size flag only affects goroutine stacks,
# not the system stack used with -scheduler=none, hence the linker flag.
# `verify-wasm-stack` asserts the produced binaries actually carry that stack
# size, so a TinyGo upgrade that stops honoring the target-JSON ldflags fails
# CI instead of silently regressing. It is kept out of the build targets (it
# needs python3) and runs as a separate step in CI and in the release script.
WASM_STACK_SIZE := 1048576

# In CI we disable workspace mode.
ifeq ($(CI),true)
  GOWORK_ENV := GOWORK=off
  MODFLAG := 
else
  GOWORK_ENV :=
  MODFLAG :=
endif

GREEN  := $(shell tput -Txterm setaf 2)
YELLOW := $(shell tput -Txterm setaf 3)
WHITE  := $(shell tput -Txterm setaf 7)
CYAN   := $(shell tput -Txterm setaf 6)
RESET  := $(shell tput -Txterm sgr0)

.PHONY: all test build vendor fuzz

all: help
## Build:
build: build-modules build-relayproxy build-jsonschema-generator build-cli  ## Build all the binaries and put the output in out/bin/

create-out-dir:
	mkdir -p out/bin
	mkdir -p out/contrib

build-relayproxy: create-out-dir ## Build the relay proxy in out/bin/
	CGO_ENABLED=0 GO111MODULE=on $(GOWORK_ENV) $(GOCMD) build $(MODFLAG) -o out/bin/relayproxy ./cmd/relayproxy/

# Single source of truth for the FIPS module version.
GOFIPS140_VERSION := $(shell cat .fips-version | tr -d '[:space:]')

build-relayproxy-fips: create-out-dir ## Build the relay proxy in FIPS 140-3 mode in out/bin/
	CGO_ENABLED=0 GOFIPS140=$(GOFIPS140_VERSION) GO111MODULE=on $(GOWORK_ENV) $(GOCMD) build $(MODFLAG) -o out/bin/relayproxy-fips ./cmd/relayproxy/

# Local docker image of the relay proxy, built from source. The DockerfileGoreleaser*
# files are release artifacts (they only COPY an already cross-compiled binary), so
# cmd/relayproxy/Dockerfile.local is the one that can be built by hand.
RELAYPROXY_IMAGE ?= go-feature-flag:local
RELAYPROXY_IMAGE_VERSION ?= localdev

build-relayproxy-docker: ## Build a local docker image of the relay proxy from source
	$(DOCKERCMD) build -f cmd/relayproxy/Dockerfile.local \
		--build-arg VERSION=$(RELAYPROXY_IMAGE_VERSION) \
		-t $(RELAYPROXY_IMAGE) .

build-cli: create-out-dir ## Build the cli in out/bin/
	CGO_ENABLED=0 GO111MODULE=on $(GOWORK_ENV) $(GOCMD) build $(MODFLAG) -o out/bin/cli ./cmd/cli/

build-jsonschema-generator: create-out-dir ## Build the jsonschema-generator in out/bin/
	CGO_ENABLED=0 GO111MODULE=on $(GOWORK_ENV) $(GOCMD) build $(MODFLAG) -o out/bin/jsonschema-generator ./cmd/jsonschema-generator/

build-wasm: create-out-dir ## Build the wasm evaluation library in out/bin/
	cd cmd/wasm && $(TINYGOCMD) build -o ../../out/bin/gofeatureflag-evaluation.wasm -target ./targets/wasm-stack1m.json -opt=2 -opt=s --no-debug -scheduler=none

build-wasi: create-out-dir ## Build the wasi evaluation library in out/bin/
	cd cmd/wasm && $(TINYGOCMD) build -o ../../out/bin/gofeatureflag-evaluation.wasi -target ./targets/wasi-stack1m.json -opt=2 -opt=s --no-debug -scheduler=none

verify-wasm-stack: ## Assert the built wasm/wasi binaries carry the expected shadow stack size (run by CI, needs python3)
	python3 .github/ci-scripts/verify-wasm-stack.py out/bin/gofeatureflag-evaluation.wasm $(WASM_STACK_SIZE)
	python3 .github/ci-scripts/verify-wasm-stack.py out/bin/gofeatureflag-evaluation.wasi $(WASM_STACK_SIZE)

build-modules:  ## Run build command to build all modules in the workspace
	@echo "Building all modules in the workspace..."
	@$(foreach module, $(ALL_GO_MOD_DIRS), (echo "→ Building $(module)"; CGO_ENABLED=0 GO111MODULE=on $(GOWORK_ENV) $(GOCMD) build $(MODFLAG) ./...);)

# cmd/migration is not part of the workspace: it depends on the packages of the other vendors, which must never reach
# the dependencies of the other modules.
build-migration: create-out-dir ## Build the migration service in out/bin/
	cd cmd/migration && CGO_ENABLED=0 GOWORK=off $(GOCMD) build -o ../../out/bin/migration .

test-migration: ## Run the tests of the migration service
	cd cmd/migration && GOWORK=off $(GOCMD) test -race ./...

lint-migration: ## Run the linter on the migration service
	cd cmd/migration && GOWORK=off golangci-lint run --config ../../.golangci.yml ./...

build-doc: ## Build the documentation
	cd website; \
	npm i && npm run build

clean: ## Remove build related file
	-rm -fr ./bin ./out ./release
	-rm -f ./junit-report.xml checkstyle-report.xml ./coverage.xml ./profile.cov yamllint-checkstyle.xml ./coverage-*.cov.tmp
	-rm -rf vendor
	-rm -f go.work.sum go.work

vendor: tidy ## Copy of all packages needed to support builds and tests in the vendor directory
ifneq ($(CI),)
	$(GOWORK_ENV) $(GOCMD) mod vendor
else
	$(GOWORK_ENV) $(GOCMD) work vendor
endif

tidy: ## Run go mod tidy for all modules in the workspace
ifeq ($(CI),)
	$(GOWORK_ENV) $(GOCMD) work sync
endif
	@$(foreach module, $(ALL_GO_MOD_DIRS), (echo "→ Tidying $(module)"; cd $(module) && $(GOWORK_ENV) $(GOCMD) mod tidy);)

tidy-check: tidy ## Check that go.mod and go.sum are tidy (fails if there are uncommitted changes after tidy)
	git diff --exit-code --quiet go.mod go.sum modules/core/go.mod modules/core/go.sum cmd/wasm/go.mod cmd/wasm/go.sum

verify: ## Run go mod verify for all modules to validate checksums match go.sum
	@$(foreach module, $(ALL_GO_MOD_DIRS), (echo "→ Verifying $(module)"; cd $(module) && $(GOWORK_ENV) $(GOCMD) mod verify) &&) true

## Dev:
# The replace is needed because xitongsys/parquet-go-source pulls cloud.google.com/go/compute v1.5.0
# (via gocloud.dev v0.26.0), which still contains the metadata package and clashes with
# cloud.google.com/go/compute/metadata in workspace mode. v1.12.0 is the first version without it.
# Remove it once we drop xitongsys/parquet-go.
#
# "go work sync" pushes the root module's dependency versions into modules/core and cmd/wasm.
# All 3 modules are on go 1.26 (TinyGo 0.45 needs Go 1.26+ to build cmd/wasm).
workspace-init:
	go work init
	$(foreach module, $(ALL_GO_MOD_DIRS), go work use $(module);)
	go work edit -replace cloud.google.com/go/compute=cloud.google.com/go/compute@v1.12.0
	go work sync

watch-relayproxy: ## Launch the relay proxy in watch mode.
	docker run -it --rm -w /go/src/github.com/thomaspoignant/go-feature-flag/ \
		-v $(shell pwd):/go/src/github.com/thomaspoignant/go-feature-flag \
		-v $(shell pwd)/cmd/relayproxy/testdata/config/valid-file.yaml:/goff/goff-proxy.yaml \
		-p 1031:1031 cosmtrek/air \
		--build.cmd "$(GOWORK_ENV) go build $(MODFLAG) -o out/bin/relayproxy ./cmd/relayproxy/" \
		--build.bin "./out/bin/relayproxy"

watch-doc: ## Launch a local server to work on the documentation
	cd website; \
    	npm i && npx docusaurus start

serve-doc: ## Serve the doc build by the build-doc target
	cd website; \
		npm run serve

swagger: ## Build swagger documentation
	$(GOWORK_ENV) $(GOCMD) install github.com/swaggo/swag/cmd/swag@latest
	cd cmd/relayproxy && swag init --parseDependency --parseDepth=1 --parseInternal --markdownFiles docs

generate-helm-docs: ## Generates helm documentation for the project
	$(GOWORK_ENV) $(GOCMD) install github.com/norwoodj/helm-docs/cmd/helm-docs@v1.15.1
	helm-docs

bump-wasm-contrib: create-out-dir ## Bump WASM version in the different contrib repositories (usage: make bump-wasm-contrib VERSION=v2.0.12)
	@if [ -z "$(VERSION)" ]; then \
		echo "$(RED)Error: VERSION is required$(RESET)"; \
		echo "Usage: VERSION=v1.2.3 make bump-wasm-contrib"; \
		exit 1; \
	fi
	cd .github/ci-scripts/bump-wasm-contrib && $(GOCMD) run main.go $(VERSION)

## Test:
test: ## Run the tests of the project
	@for module in $(ALL_GO_MOD_DIRS); do \
		echo "→ Testing $$module"; \
		cd $$module && CGO_ENABLED=1 GO111MODULE=on $(GOWORK_ENV) $(GOCMD) test -v -race -tags=docker ./... || exit 1;  \
		cd - >/dev/null; \
	done

fuzz: ## Run every fuzz test for a bounded time (usage: make fuzz FUZZTIME=10s)
	@FUZZTIME="$(or $(FUZZTIME),10s)" GOWORK_ENV="$(GOWORK_ENV)" GOCMD="$(GOCMD)" .github/ci-scripts/fuzz.sh $(ALL_GO_MOD_DIRS)

provider-tests: ## Run the integration tests for the Open Feature Providers
	./openfeature/provider_tests/integration_tests.sh

coverage: ## Run the tests of the project and export the coverage for all modules
	@rm -f coverage*.cov coverage*.cov.tmp
	@for module in $(ALL_GO_MOD_DIRS); do \
		echo "Running coverage for $$module..."; \
		export original_path=$(shell pwd); \
		covfile="coverage-$$(basename $$module).cov.tmp"; \
		cd $$module && $(GOWORK_ENV) $(GOTEST) -cover -covermode=count -tags=docker -coverprofile=$${original_path}/$${covfile} ./... || exit 1; \
		cd $$original_path; \
	done
	@echo "mode: count" > coverage.cov && cat *.cov.tmp | grep -v "mode: count" | grep -v "/examples/" >> coverage.cov
	@rm -f *.cov.tmp

bench: ## Launch the benchmark test
	 $(GOWORK_ENV) $(GOTEST) -tags=bench -bench Benchmark -cpu 2 -run=^$$

## Lint:
lint: ## Use golintci-lint on all the modules of the project
	mkdir -p ./bin
	curl -sSfL https://golangci-lint.run/install.sh | sh -s -- -b ./bin
	@$(foreach module, $(ALL_GO_MOD_DIRS), (echo "→ Linting $(module)"; cd $(module) && $(CURDIR)/bin/golangci-lint run --timeout=5m --config $(CURDIR)/.golangci.yml ./...) &&) true

vuln-check: ## Run govulncheck on all modules in the workspace
	@which govulncheck > /dev/null 2>&1 || $(GOCMD) install golang.org/x/vuln/cmd/govulncheck@latest
	@for module in $(ALL_GO_MOD_DIRS); do \
		echo "→ Checking vulnerabilities in $$module"; \
		cd $$module && $(GOWORK_ENV) govulncheck ./... || exit 1; \
		cd - >/dev/null; \
	done

vuln-check-relayproxy: ## Run govulncheck on the relay proxy only
	@which govulncheck > /dev/null 2>&1 || $(GOCMD) install golang.org/x/vuln/cmd/govulncheck@latest
	$(GOWORK_ENV) govulncheck ./cmd/relayproxy/...

## Help:
help: ## Show this help.
	@echo ''
	@echo 'Usage:'
	@echo '  ${YELLOW}make${RESET} ${GREEN}<target>${RESET}'
	@echo ''
	@echo 'Targets:'
	@awk 'BEGIN {FS = ":.*?## "} { \
		if (/^[a-zA-Z_-]+:.*?##.*$$/) {printf "    ${YELLOW}%-20s${GREEN}%s${RESET}\n", $$1, $$2} \
		else if (/^## .*$$/) {printf "  ${CYAN}%s${RESET}\n", substr($$1,4)} \
		}' $(MAKEFILE_LIST)
