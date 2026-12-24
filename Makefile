VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
VERSION_PKG := github.com/pfsantosdasilva/cx-account-monitor/internal/version.Version

GOBIN := $(shell go env GOPATH)/bin
export PATH := $(PATH):$(GOBIN)

.PHONY: help fmt fmt-fix lint test test-integration build vuln dev worker evaluator sim-schedule metrics emit-telemetry simulate e2e load down clean

help: ## Show targets
	@grep -E '^[a-z0-9-]+:.*## ' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "%-16s %s\n", $$1, $$2}'

fmt: ## Fail if any file is not gofmt-formatted
	@out="$$(gofmt -l .)"; if [ -n "$$out" ]; then echo "not formatted:"; echo "$$out"; exit 1; fi

fmt-fix: ## Format files in place
	gofmt -w .

lint: ## go vet + golangci-lint
	go vet ./...
	golangci-lint run ./...

test: ## Tests with race detector and coverage
	go test -race -count=1 -coverprofile=coverage.out ./...

test-integration: ## Integration tests against the compose stack
	docker compose up -d --wait
	AWS_ACCESS_KEY_ID=local AWS_SECRET_ACCESS_KEY=local go test -race -count=1 -tags=integration ./...

dev: ## Start the compose stack and run the API locally
	docker compose up -d --wait
	@envfile=.env; [ -f $$envfile ] || envfile=.env.example; \
	unset AWS_PROFILE AWS_SESSION_TOKEN; \
	set -a; . ./$$envfile; set +a; go run ./cmd/localsetup && go run -ldflags "-X $(VERSION_PKG)=$(VERSION)" ./cmd/api

worker: ## Start the compose stack and run the queue consumer locally
	docker compose up -d --wait
	@envfile=.env; [ -f $$envfile ] || envfile=.env.example; \
	unset AWS_PROFILE AWS_SESSION_TOKEN; \
	set -a; . ./$$envfile; set +a; go run ./cmd/localsetup && go run -ldflags "-X $(VERSION_PKG)=$(VERSION)" ./cmd/worker

evaluator: ## Start the compose stack and evaluate the alert rules every minute (ARGS="-once")
	docker compose up -d --wait
	@envfile=.env; [ -f $$envfile ] || envfile=.env.example; \
	unset AWS_PROFILE AWS_SESSION_TOKEN; \
	set -a; . ./$$envfile; set +a; go run ./cmd/localsetup && go run -ldflags "-X $(VERSION_PKG)=$(VERSION)" ./cmd/evaluator $(ARGS)

sim-schedule: ## Start the compose stack and send the last slot of demo traffic to the queue
	docker compose up -d --wait
	@envfile=.env; [ -f $$envfile ] || envfile=.env.example; \
	unset AWS_PROFILE AWS_SESSION_TOKEN; \
	set -a; . ./$$envfile; set +a; go run ./cmd/localsetup && go run -ldflags "-X $(VERSION_PKG)=$(VERSION)" ./cmd/simschedule $(or $(ARGS),-once)

metrics: ## Print the local metrics of an account (ARGS="-account acct-demo-001")
	@envfile=.env; [ -f $$envfile ] || envfile=.env.example; \
	unset AWS_PROFILE AWS_SESSION_TOKEN; \
	set -a; . ./$$envfile; set +a; go run ./cmd/metricspeek $(ARGS)

emit-telemetry: ## Send sample telemetry to the local API (ARGS="-n 10 -status error")
	@envfile=.env; [ -f $$envfile ] || envfile=.env.example; \
	set -a; . ./$$envfile; set +a; go run ./cmd/emittelemetry $(ARGS)

simulate: ## Send simulated traffic to the local API (ARGS="-scenario spike")
	@envfile=.env; [ -f $$envfile ] || envfile=.env.example; \
	set -a; . ./$$envfile; set +a; go run ./cmd/simulator $(ARGS)

e2e: ## Local end-to-end gate (starts and removes the compose stack)
	./scripts/e2e.sh

load: ## Local load test (starts and removes the compose stack)
	./scripts/load.sh

down: ## Stop the compose stack and remove volumes
	docker compose down -v

build: ## Compile every package
	go build -ldflags "-X $(VERSION_PKG)=$(VERSION)" ./...

vuln: ## Known-vulnerability scan
	go run golang.org/x/vuln/cmd/govulncheck@latest ./...

clean: ## Remove build output
	rm -rf dist coverage.out
