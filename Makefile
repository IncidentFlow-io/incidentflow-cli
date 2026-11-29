BIN       := incidentflow
BUILD_DIR := ./bin
MODULE    := github.com/incidentflow/incidentflow-cli
CMD       := ./cmd/incidentflow
VERSION   ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS   := -s -w -X $(MODULE)/internal/cli.Version=$(VERSION)

.PHONY: build install test lint clean

build:
	GOWORK=off go build -ldflags "$(LDFLAGS)" -o $(BUILD_DIR)/$(BIN) $(CMD)

install:
	GOWORK=off go install -ldflags "$(LDFLAGS)" $(CMD)

test:
	GOWORK=off go test ./...

lint:
	golangci-lint run ./...

clean:
	rm -rf $(BUILD_DIR)
