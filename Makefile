# modelbox build helpers. The VM building this has little RAM, so builds are
# limited to two parallel compile jobs by default (override with GOFLAGS).
GO      ?= go
GOFLAGS ?= -p=2
export GOFLAGS

PROTO_DIR := internal/proto
PROTOS    := $(wildcard $(PROTO_DIR)/modelbox/v1/*.proto)
GOFILES    = $(shell git ls-files --cached --others --exclude-standard '*.go' | grep -v '\.pb\.go$$')

.PHONY: all proto build test test-short lint fmt catalog catalog-check tidy

all: lint test build

## proto: regenerate Go code from .proto files (needs protoc, protoc-gen-go, protoc-gen-go-grpc)
proto:
	protoc -I $(PROTO_DIR) \
		--go_out=$(PROTO_DIR) --go_opt=paths=source_relative \
		--go-grpc_out=$(PROTO_DIR) --go-grpc_opt=paths=source_relative \
		$(PROTOS)

## build: compile all packages and commands
build:
	$(GO) build ./...

## test: run all unit tests with the race detector
test:
	$(GO) test -race ./...

test-short:
	$(GO) test -short ./...

## lint: go vet + gofmt check + catalog freshness
lint: catalog-check
	$(GO) vet ./...
	@out=$$(gofmt -l $(GOFILES)); \
	if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi

fmt:
	gofmt -w $(GOFILES)

## catalog: regenerate templates/catalog.json from templates/*.yaml
catalog:
	$(GO) run ./cmd/catalog-gen -dir templates -out templates/catalog.json

## catalog-check: fail if templates/catalog.json is stale or a template is invalid
catalog-check:
	$(GO) run ./cmd/catalog-gen -dir templates -out templates/catalog.json -check

tidy:
	$(GO) mod tidy
