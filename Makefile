# Ulmetry build targets.
#
# Works from PowerShell, cmd or Git Bash on Windows (it needs Git for Windows'
# bash for the recipes) and natively on Linux/macOS.

ifeq ($(OS),Windows_NT)
  # Use Git for Windows' bash so recipes behave the same as on Linux.
  SHELL := C:/Progra~1/Git/bin/bash.exe
  EXE   := .exe
else
  SHELL := /bin/bash
  EXE   :=
endif

MODULE   := github.com/praveshphp/ulmetry
VERSION  ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS  := -s -w -X $(MODULE)/internal/version.Version=$(VERSION)
# The licence public key (from `ulm-server license keygen`) is built into
# release servers only; other builds trust the development key.
LICENSE_PUB ?= $(shell cat deploy/license.pub 2>/dev/null)
SERVER_LDFLAGS := $(LDFLAGS) -X $(MODULE)/internal/license.releasePublicKey=$(LICENSE_PUB)
BIN      := bin
DATA     ?= ./data
WSL_DISTRO ?= Ubuntu

.PHONY: build build-server build-agent test bench run-server run-agent web proto release release-windows clean tidy tracegen stripefake wp-test

## build: server for this OS + Linux agent (amd64)
build: build-server build-agent

build-server:
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o $(BIN)/ulm-server$(EXE) ./cmd/ulm-server

# The agent reads Linux /proc, so it is always built for Linux.
build-agent:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags "$(LDFLAGS)" -o $(BIN)/ulm-agent-linux-amd64 ./cmd/ulm-agent

## test: unit tests for every package
test:
	go test ./...

## tracegen: send demo OpenTelemetry traces (make tracegen KEY=ulm_... [OTLP=http://localhost:4318] [RPS=20] [DURATION=1m])
OTLP ?= http://localhost:4318
RPS ?= 20
DURATION ?= 1m
tracegen:
	go run ./tools/tracegen -endpoint $(OTLP) -key $(KEY) -rps $(RPS) -duration $(DURATION)

## stripefake: a local stand-in for Stripe (billing without an account); see tools/stripefake
WEBHOOK ?= http://127.0.0.1:8080/api/v1/billing/webhook
stripefake:
	go run ./tools/stripefake -listen 127.0.0.1:12111 -webhook $(WEBHOOK) -secret whsec_dev

## wp-test: test the WordPress plugin core against a running server: make wp-test KEY=ulm_... (needs php with curl)
PHP ?= php
SERVER ?= http://127.0.0.1:8080
wp-test:
	ULMETRY_KEY=$(KEY) $(PHP) wordpress/test/run.php $(SERVER)

## bench: hot-path benchmarks with allocation counts
bench:
	go test -run '^$$' -bench . -benchmem ./...

## run-server: dev server on :8080 with data in ./data
run-server:
	go run ./cmd/ulm-server serve -data $(DATA) -listen :8080

## run-agent: build the Linux agent and run it (inside WSL on Windows)
ifeq ($(OS),Windows_NT)
run-agent: build-agent
	wsl -d $(WSL_DISTRO) --cd "$(CURDIR)" -- ./deploy/dev/run-agent.sh
else
run-agent: build-agent
	./deploy/dev/run-agent.sh
endif

## web: build the dashboard into web/dist (embedded by the server)
web:
	cd web && npm install --no-audit --no-fund && npm run build

## proto: regenerate Go code from proto/*.proto (needs protoc, protoc-gen-go, protoc-gen-go-vtproto)
proto:
	protoc -I proto \
	  --go_out=. --go_opt=module=$(MODULE) \
	  --go-vtproto_out=. --go-vtproto_opt=module=$(MODULE),features=marshal+unmarshal+size+pool \
	  --go-vtproto_opt=pool=$(MODULE)/proto/ulmetry/v1.MetricBatch \
	  --go-vtproto_opt=pool=$(MODULE)/proto/ulmetry/v1.HostInfo \
	  --go-vtproto_opt=pool=$(MODULE)/proto/ulmetry/v1.Sample \
	  --go-vtproto_opt=pool=$(MODULE)/proto/ulmetry/v1.Label \
	  --go-vtproto_opt=pool=$(MODULE)/proto/ulmetry/v1.Process \
	  --go-vtproto_opt=pool=$(MODULE)/proto/ulmetry/v1.LogBatch \
	  --go-vtproto_opt=pool=$(MODULE)/proto/ulmetry/v1.LogEntry \
	  proto/ulmetry/v1/*.proto
	protoc -I proto \
	  --go_out=. --go_opt=module=$(MODULE) \
	  --go-vtproto_out=. --go-vtproto_opt=module=$(MODULE),features=marshal+unmarshal+size \
	  proto/ulmetry/otlp/otlp.proto

## release: static Linux binaries (server with embedded agents) + tarballs for amd64 and arm64 in dist/
release: web
	@if [ -z "$(LICENSE_PUB)" ] && [ "$(ALLOW_DEV_LICENSE)" != "1" ]; then echo "deploy/license.pub is missing: run ulm-server license keygen first (or ALLOW_DEV_LICENSE=1 for a test build)"; exit 1; fi
	@rm -rf dist internal/agentdist/bin && mkdir -p dist internal/agentdist/bin
	@# Agents first: the server embeds them (build tag agentdist) for install.sh.
	for arch in amd64 arm64; do \
	  CGO_ENABLED=0 GOOS=linux GOARCH=$$arch go build -trimpath -ldflags "$(LDFLAGS)" -o internal/agentdist/bin/ulm-agent-linux-$$arch ./cmd/ulm-agent || exit 1; \
	done
	for arch in amd64 arm64; do \
	  CGO_ENABLED=0 GOOS=linux GOARCH=$$arch go build -trimpath -tags agentdist -ldflags "$(SERVER_LDFLAGS)" -o dist/ulm-server-linux-$$arch ./cmd/ulm-server || exit 1; \
	  cp internal/agentdist/bin/ulm-agent-linux-$$arch dist/; \
	  pkg=ulmetry-$(VERSION)-linux-$$arch; mkdir -p dist/$$pkg; \
	  cp dist/ulm-server-linux-$$arch dist/$$pkg/ulm-server; cp dist/ulm-agent-linux-$$arch dist/$$pkg/ulm-agent; \
	  cp deploy/systemd/ulm-server.service README.md dist/$$pkg/; \
	  tar -C dist -czf dist/$$pkg.tar.gz $$pkg && rm -rf dist/$$pkg || exit 1; \
	done
	@rm -rf internal/agentdist/bin
	@ls -lh dist

## release-windows: ulm-server.exe for Windows (amd64) with the Linux agents built in, in dist/
release-windows: web
	@if [ -z "$(LICENSE_PUB)" ] && [ "$(ALLOW_DEV_LICENSE)" != "1" ]; then echo "deploy/license.pub is missing: run ulm-server license keygen first (or ALLOW_DEV_LICENSE=1 for a test build)"; exit 1; fi
	@mkdir -p dist internal/agentdist/bin
	for arch in amd64 arm64; do \
	  CGO_ENABLED=0 GOOS=linux GOARCH=$$arch go build -trimpath -ldflags "$(LDFLAGS)" -o internal/agentdist/bin/ulm-agent-linux-$$arch ./cmd/ulm-agent || exit 1; \
	done
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -tags agentdist -ldflags "$(SERVER_LDFLAGS)" -o dist/ulm-server-windows-amd64.exe ./cmd/ulm-server
	@rm -rf internal/agentdist/bin
	@ls -lh dist/ulm-server-windows-amd64.exe

tidy:
	go mod tidy

clean:
	rm -rf $(BIN) dist
