SHELL := /usr/bin/env bash
.PHONY: all dev dev-agent dev-web build build-web build-go server-tools test test-go test-web e2e lint lint-go lint-web fmt clean check gen-icons package-linux package-macos package-windows package-all linux-capture-helper linux-viewer-helper

BIN_DIR := bin
DIST_DIR := dist
VERSION ?= 0.1.0
AGENT_BIN := $(BIN_DIR)/tailassist-agent
DESKTOP_BIN := $(BIN_DIR)/tailassist-desktop
UPDATER_BIN := $(BIN_DIR)/tailassist-updater
ADDR ?= 127.0.0.1:7443
TS_BUILD_TAGS := $(shell tr -d '\r\n' < scripts/ts-build-tags.txt)

all: build

dev: dev-agent

dev-agent:
	go run ./apps/agent --dev-local --addr $(ADDR)

dev-web:
	bun run dev:web

build: build-web build-go

build-web:
	bun run build:web

build-go:
	@mkdir -p $(BIN_DIR)
	go build -tags "embedui,$(TS_BUILD_TAGS)" -o $(AGENT_BIN) ./apps/agent
	go build -tags "embedui,$(TS_BUILD_TAGS)" -o $(DESKTOP_BIN) ./apps/desktop
	go build -o $(UPDATER_BIN) ./apps/updater-helper

# Deliberately outside the desktop build and installers. No enrollment or service registration.
server-tools:
	@mkdir -p $(BIN_DIR)/server
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -tags "$(TS_BUILD_TAGS)" -ldflags "-s -w" -o $(BIN_DIR)/server/tailassist-server-monitor ./apps/server-monitor
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags "-s -w" -o $(BIN_DIR)/server/tailassist-serverctl-darwin-arm64 ./apps/serverctl
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o $(BIN_DIR)/server/tailassist-serverctl-linux-amd64 ./apps/serverctl

test: test-go test-web

test-go:
	go test -race ./...

test-web:
	bun run typecheck
	bun run test:web
	bun run test:site
	node --test scripts/gen-icons.test.mjs
	bun run test:worker

e2e: build
	bun run bench:cdp
	bun run test:e2e

lint: lint-go lint-web

lint-go:
	go vet ./...

lint-web:
	bun run lint

fmt:
	gofmt -s -w ./apps ./internal
	bun run fmt

check:
	./scripts/check.sh

# Native Linux PipeWire + VA-API capture helper (C). Built next to the desktop
# binary, where the Wayland capturer looks for it. Needs a C compiler and
# libpipewire-0.3-dev libva-dev libavcodec-dev libavfilter-dev libavutil-dev.
linux-capture-helper:
	@mkdir -p $(BIN_DIR)
	$(MAKE) -C apps/desktop/build/linux OUT=$(abspath $(BIN_DIR))/tailassist-linux-capture

# Native Linux VA-API / DMA-BUF zero-copy viewer helper (C11).
linux-viewer-helper:
	@mkdir -p $(BIN_DIR)
	$(MAKE) -C apps/desktop/build/linux viewer VIEWER_OUT=$(abspath $(BIN_DIR))/tailassist-linux-viewer

gen-icons:
	node scripts/gen-desktop-icons.mjs
	node scripts/gen-pwa-icons.mjs

package-linux: build-web
	./scripts/package-linux.sh $(VERSION) amd64 $(DIST_DIR)

package-macos: build-web
	./scripts/package-macos.sh $(VERSION) arm64 $(DIST_DIR)

package-windows: build-web
	./scripts/package-windows.sh $(VERSION) amd64 $(DIST_DIR)

package-all: package-linux package-macos package-windows

clean:
	rm -rf $(BIN_DIR) $(DIST_DIR) internal/webui/dist apps/web/dist
