BIN       := incidentflow
BUILD_DIR := ./bin
MODULE    := github.com/incidentflow/incidentflow-cli
CMD       := ./cmd/incidentflow
VERSION   ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT    ?= $(shell git rev-parse --short HEAD 2>/dev/null)
BUILT_AT  ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS   := -s -w -X $(MODULE)/internal/cli.Version=$(VERSION) \
             -X $(MODULE)/internal/cli.Commit=$(COMMIT) \
             -X $(MODULE)/internal/cli.BuiltAt=$(BUILT_AT)

.PHONY: build install test check docs bench lint clean

build:
	GOWORK=off go build -ldflags "$(LDFLAGS)" -o $(BUILD_DIR)/$(BIN) $(CMD)

install:
	GOWORK=off go install -ldflags "$(LDFLAGS)" $(CMD)

test:
	GOWORK=off go test ./...

# What CI runs.
check:
	test -z "$$(gofmt -l .)"
	GOWORK=off go vet ./...
	GOWORK=off go test -race ./...

# Regenerates docs/commands.json, the source of the command reference on
# incidentflow.io (copy it to public/cli/commands.json there).
docs:
	UPDATE_DOCS=1 GOWORK=off go test ./internal/cli -run TestCommandReferenceIsCurrent -count=1

# Needs INCIDENTFLOW_API_URL and INCIDENTFLOW_API_TOKEN; use a local API, see
# tests/bench/main.go. Example: make bench ARGS="-n 100 -incident <id>"
bench: build
	GOWORK=off go run ./tests/bench -bin $(BUILD_DIR)/$(BIN) $(ARGS)

lint:
	golangci-lint run ./...

clean:
	rm -rf $(BUILD_DIR)
