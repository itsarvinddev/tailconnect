SHELL := /usr/bin/env bash
.PHONY: all dev dev-agent dev-web build build-web build-go test test-go test-web lint lint-go lint-web fmt clean check

BIN_DIR := bin
AGENT_BIN := $(BIN_DIR)/tailassist-agent
DESKTOP_BIN := $(BIN_DIR)/tailassist-desktop
ADDR ?= 127.0.0.1:7443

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
	go build -tags embedui -o $(AGENT_BIN) ./apps/agent
	go build -tags embedui -o $(DESKTOP_BIN) ./apps/desktop

test: test-go test-web

test-go:
	go test -race ./...

test-web:
	bun run typecheck
	bun run test:web
	bun run test:worker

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

clean:
	rm -rf $(BIN_DIR) internal/webui/dist apps/web/dist
