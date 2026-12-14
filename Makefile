# Agry — Reproducible Build, Test & Packaging Targets
VERSION ?= 0.1.0
COMMIT  := $(shell git rev-parse --short HEAD 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.buildVersion=$(VERSION) -X main.buildCommit=$(COMMIT)

.PHONY: all test vet fmt-check build-linux build-windows package-windows clean

all: vet test build-windows

vet:
	go vet ./...

fmt-check:
	@test -z "$$(gofmt -l .)" || (echo "Run gofmt -w . on:" && gofmt -l . && exit 1)

test:
	go test -race -count=1 ./...

build-linux:
	mkdir -p dist
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/agry ./cmd/agry

build-windows:
	mkdir -p dist
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/agry.exe ./cmd/agry

package-windows:
	VERSION=$(VERSION) ./scripts/build-windows.sh

clean:
	rm -rf dist bin
