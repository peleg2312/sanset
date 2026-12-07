# Build the UI, then one static binary with the UI embedded.
VERSION ?= $(shell git describe --always --dirty 2>/dev/null || echo dev)

.PHONY: all web build test test-scale demo-web clean
all: build

web:
	cd web && npm ci --no-audit --no-fund && npm run build

build: web
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o bin/sanset ./cmd/sanset

test:
	go vet ./... && go test -race -short ./...
	cd web && npm run typecheck

test-scale:
	go test -run TestBuildAtScale -v ./internal/topology/

# Clickable browser demo (docs/demo.md): static files in web/dist-demo. Never shipped.
demo-web:
	cd web && npm ci --no-audit --no-fund
	web/demo/build.sh

clean:
	rm -rf bin web/dist/assets web/dist/index.html
