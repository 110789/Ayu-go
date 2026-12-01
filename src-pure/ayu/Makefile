VERSION ?= 2.1.24
GOOS ?= linux
GOARCH ?= $(shell go env GOARCH)

.PHONY: all test test-core vet build clean

all: test build

vet:
	go vet ./...

test:
	go vet ./...
	go test ./...

test-core:
	go test ./internal/...

build:
	mkdir -p dist
	GOTOOLCHAIN=local CGO_ENABLED=0 GOOS=$(GOOS) GOARCH=$(GOARCH) go build -buildvcs=false -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o dist/Ayu-go ./cmd/ayu

clean:
	rm -rf dist
