# Agri Drive Thru — Reproducible Build, Test & Packaging Targets
VERSION ?= $(shell bash scripts/verify-version-sync.sh --print-version 2>/dev/null || echo 1.0.0-rc.20)
COMMIT  := $(shell git rev-parse --short HEAD 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.buildVersion=$(VERSION) -X main.buildCommit=$(COMMIT)

.PHONY: all verify-version test vet fmt-check build-linux build-windows package-windows package-android clean

all: verify-version vet test build-windows

verify-version:
	bash scripts/verify-version-sync.sh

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

package-android:
	VERSION=$(VERSION) ./scripts/build-android-apks.sh

clean:
	rm -rf dist bin
