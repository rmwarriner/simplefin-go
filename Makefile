BINARY := simplefin-go
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X github.com/rmwarriner/simplefin-go/internal/cli.Version=$(VERSION)

.PHONY: build test lint fmt install snapshot clean

build:
	go build -ldflags "$(LDFLAGS)" -o $(BINARY) ./cmd/simplefin-go

test:
	go test -race ./...

lint:
	go vet ./...
	go mod tidy -diff
	@test -z "$$(gofmt -l .)" || (echo "gofmt needed:"; gofmt -l .; exit 1)
	golangci-lint run

fmt:
	gofmt -w .

install:
	go install -ldflags "$(LDFLAGS)" ./cmd/simplefin-go

snapshot:
	goreleaser release --snapshot --clean

clean:
	rm -rf $(BINARY) dist
