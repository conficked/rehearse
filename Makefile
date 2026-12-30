BINARY := bin/rehearse
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
DATE ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS := -s -w -X github.com/conficked/rehearse/internal/cli.Version=$(VERSION) -X github.com/conficked/rehearse/internal/cli.Commit=$(COMMIT) -X github.com/conficked/rehearse/internal/cli.BuildDate=$(DATE)

.PHONY: build test vet clean

build:
	@mkdir -p bin
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o $(BINARY) ./cmd/rehearse

test:
	go test -race -v ./...

vet:
	go vet ./...

clean:
	rm -rf bin coverage.out
