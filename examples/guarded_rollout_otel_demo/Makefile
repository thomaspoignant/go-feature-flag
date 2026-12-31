# Test bed of the guarded rollouts: the OpenTelemetry Demo with the flags of GO Feature Flag. `make help` lists the commands.
SHELL := /bin/bash

# Source of the relay proxy. Another checkout can be given: make up RELAY_SRC=/path/to/go-feature-flag
RELAY_SRC ?= ../..
GOARCH ?= $(shell docker version --format '{{.Server.Arch}}' 2>/dev/null || go env GOARCH)
GO_BUILD := GOWORK=off CGO_ENABLED=0 GOOS=linux GOARCH=$(GOARCH) go build -trimpath -ldflags="-s -w"
FLAGS_FILE := .run/flags/flags.goff.yaml
LOAD_URL := http://127.0.0.1:$(or $(LOAD_PORT),18089)
SHOP_URL := http://127.0.0.1:$(or $(SHOP_PORT),18080)
READY := / /api/products /api/data?contextKeys=books /api/recommendations?productIds=OLJCESPC7Z /api/cart?sessionId=ready \
	/images/products/RedFlashlight.jpg
BRIDGE_URL := http://127.0.0.1:$(or $(BRIDGE_PORT),18013)

# Traffic of `make load`
export RATE ?= 2
export SWING ?= 0.3
export USERS ?= 1000
export CHECKOUT ?= 0.7

.PHONY: help build up down load load-stop load-config load-reset status flag reset-flags record traces logs

help: ## Show this help
	@grep -E '^[a-z-]+:.*## ' $(MAKEFILE_LIST) | awk -F ':.*## ' '{printf "  %-12s %s\n", $$1, $$2}'

build: ## Build the relay proxy, the bridge and the load generator into .run/bin
	@mkdir -p .run/bin .run/flags .run/traces
	cd $(RELAY_SRC) && $(GO_BUILD) -o $(CURDIR)/.run/bin/relay ./cmd/relayproxy
	cd tools && $(GO_BUILD) -o $(CURDIR)/.run/bin/ ./cmd/bridge ./cmd/loadgen ./cmd/traceinfo
	cd tools && GOWORK=off go build -o $(CURDIR)/.run/bin/flagctl ./cmd/flagctl

$(FLAGS_FILE):
	@mkdir -p $(@D)
	cp flags.goff.yaml $@

up: build $(FLAGS_FILE) ## Build and start the shop, without traffic
	docker compose up -d --wait --wait-timeout 180
	@echo "waiting for the shop"; for path in $(foreach p,$(READY),"$(p)"); do \
		for i in $$(seq 90); do curl -fs -m 5 -o /dev/null "$(SHOP_URL)$$path" && break; \
			[ $$i = 90 ] && { echo "$$path does not answer: make logs"; exit 1; }; sleep 1; done; done
	@echo "the shop is ready: $(SHOP_URL)"

down: ## Stop and remove everything (.run stays)
	docker compose --profile load down --volumes --remove-orphans

load: ## Start the traffic: RATE=2 (journeys/s) SWING=0.3 USERS=1000 CHECKOUT=0.7
	docker compose --profile load up -d --no-deps --force-recreate load-generator

load-config: ## Change the traffic that runs: make load-config RATE=5 SWING=0.5 CHECKOUT=0.8
	@curl -fsS -X POST "$(LOAD_URL)/config?rate=$(RATE)&swing=$(SWING)&checkout=$(CHECKOUT)"

load-reset: ## Forget the results of the traffic so far
	@curl -fsS -X POST "$(LOAD_URL)/reset"

load-stop: ## Stop the traffic
	docker compose --profile load rm -sf load-generator

flag: $(FLAGS_FILE) ## Give a variation to a share of the users: FLAG=paymentFailure PERCENT=50 [VARIATION=on]
	@.run/bin/flagctl $(FLAGS_FILE) "$(FLAG)" "$(or $(VARIATION),on)" "$(PERCENT)" && echo "$(FLAG): $(or $(VARIATION),on) for $(PERCENT) % of the users"

reset-flags: ## Turn all the flags off
	@mkdir -p $(dir $(FLAGS_FILE))
	cp flags.goff.yaml $(FLAGS_FILE).new && mv $(FLAGS_FILE).new $(FLAGS_FILE)

status: ## Containers, CPU and memory, what the users see, where the users of the flags come from
	@docker compose --profile load ps --format 'table {{.Service}}\t{{.Status}}'
	@echo; docker stats --no-stream --format 'table {{.Name}}\t{{.CPUPerc}}\t{{.MemUsage}}' $$(docker compose --profile load ps -q)
	@echo; echo "== users"; curl -fsS $(LOAD_URL)/stats || echo "no traffic: make load"
	@echo; echo "== evaluations seen by the bridge"; curl -fsS $(BRIDGE_URL)/stats

record: ## Write the traces also to .run/traces/traces.json, from now on
	rm -f .run/traces/*
	TRACE_EXPORTERS='[otlp_http/relay,file/traces]' docker compose up -d --no-deps --force-recreate otel-collector

traces: ## Say what the recorded traces contain: ARGS='-flag paymentFailure -example'
	@.run/bin/traceinfo $(ARGS) .run/traces/traces.json

logs: ## Follow the logs of one service: make logs S=payment
	docker compose --profile load logs -f --tail 50 $(S)
