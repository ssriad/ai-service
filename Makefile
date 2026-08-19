# AI Runtime Platform — developer entry points ([A8], [25 §verification]).
#
# `make verify` is the single source of truth for "is this change admissible".
# CI runs exactly this target — no separate CI-only steps — so a green local
# run means a green pipeline ([IMPLEMENTATION-PLAN §5.1]).
#
# Proto tooling (buf + codegen plugins) is installed by `make tools`. buf
# embeds its own protobuf compiler, so no system protoc is required. All recipes
# see the installed tools via the PATH export below.

export PATH := $(shell go env GOPATH)/bin:$(PATH)

SCRATCH ?= .make
AIRLINT := $(SCRATCH)/airlint

# Call buf by absolute path: GNU Make fast-paths single-command recipes and
# execs them using its startup PATH, ignoring the export above. buf's own child
# plugin lookups (protoc-gen-go*) still honour the exported PATH.
BUF := $(shell go env GOPATH)/bin/buf

# Pinned tool versions — reproducible across every developer and CI.
BUF_VERSION              := v1.47.0
PROTOC_GEN_GO_VERSION    := v1.36.1
PROTOC_GEN_GO_GRPC_VERSION := v1.5.1

.PHONY: verify lint test analyzers-test spike-test build-airlint \
        proto proto-lint proto-check proto-breaking proto-baseline \
        tools dev-up dev-down dev-reset migrate tidy

## verify: the full admissibility gate — proto governance, analyzers, tests.
verify: proto-lint proto-check proto-breaking build-airlint lint test analyzers-test spike-test
	@echo "verify: OK"

## tools: install pinned proto toolchain (buf + codegen plugins) into GOPATH/bin.
tools:
	go install github.com/bufbuild/buf/cmd/buf@$(BUF_VERSION)
	go install google.golang.org/protobuf/cmd/protoc-gen-go@$(PROTOC_GEN_GO_VERSION)
	go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@$(PROTOC_GEN_GO_GRPC_VERSION)

## proto: regenerate Go stubs from the .proto contracts (maintainers, on change).
proto:
	$(BUF) generate

## proto-lint: enforce the proto style/structure rules ([04]).
proto-lint:
	$(BUF) lint

## proto-check: fail if committed generated code is stale w.r.t. the protos.
proto-check:
	@before=$$(find gen -type f | sort | xargs shasum | shasum); \
	$(BUF) generate; \
	after=$$(find gen -type f | sort | xargs shasum | shasum); \
	if [ "$$before" != "$$after" ]; then \
		echo "generated code is stale; run 'make proto' and commit gen/" >&2; \
		exit 1; \
	fi

## proto-breaking: reject wire-incompatible changes to the public contracts.
proto-breaking:
	$(BUF) breaking --against buf.image.bin

## proto-baseline: advance the breaking-change baseline (deliberate, reviewed).
proto-baseline:
	$(BUF) build -o buf.image.bin

## build-airlint: compile the multichecker used as go vet's vettool.
## tools/analyzers is its own module, so build from within it, to an absolute path.
build-airlint:
	@mkdir -p $(SCRATCH)
	cd tools/analyzers && go build -o $(abspath $(AIRLINT)) ./cmd/airlint

## lint: run the five architectural analyzers over the platform ([25]).
lint: build-airlint
	go vet -vettool=$(AIRLINT) ./cmd/... ./internal/... ./test/...

## test: platform unit + vertical-slice tests.
test:
	go test ./cmd/... ./internal/... ./test/...

## analyzers-test: the analyzers' own fixture-based tests (they gate the gate).
analyzers-test:
	cd tools/analyzers && go test ./...

## spike-test: SPIKE-01 harness incl. the M7 leakage guard.
spike-test:
	cd tools/descriptor-spike && go test ./...

## tidy: sync go.mod/go.sum across every module.
tidy:
	go mod tidy
	cd tools/analyzers && go mod tidy
	cd tools/descriptor-spike && go mod tidy

## dev-up: start the local infrastructure stack and apply migrations.
dev-up:
	docker compose up -d --wait
	$(MAKE) migrate

## dev-down: stop the stack, keep volumes.
dev-down:
	docker compose down

## dev-reset: stop the stack and wipe all data for a clean slate.
dev-reset:
	docker compose down -v

## migrate: apply forward-only migrations as the migrate (BYPASSRLS) role.
migrate:
	MIGRATE_DATABASE_URL="postgres://airuntime:dev@localhost:5432/airuntime?sslmode=disable" \
		go run ./cmd/migrate
