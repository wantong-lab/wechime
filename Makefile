# wx-todo-studio — Build, Test & Packaging Pipeline
#
# Targets:
#   make build-core   Build core-daemon + key-helper (CGO_ENABLED=0) and copy
#                     the Tauri externalBin sidecar into app/src-tauri/binaries/
#   make build-mcp    Build mcp-server/bin/wx-todo-mcp (CGO_ENABLED=0)
#   make build-app    Build core sidecars + MCP + Tauri .app/.dmg bundle
#   make test-all        Go (core + mcp-server), frontend, Rust, and ops tests
#   make test-ui-visual  Playwright 7-view visual/DOM regression audit
#   make verify-e2e      Hermetic end-to-end core-daemon + wx-todo-mcp smoke test
#   make clean        Remove local build artifacts (never user data)

SHELL := /bin/sh
.DEFAULT_GOAL := help

UNAME_M := $(shell uname -m)
ifeq ($(UNAME_M),arm64)
TARGET_TRIPLE := aarch64-apple-darwin
else ifeq ($(UNAME_M),x86_64)
TARGET_TRIPLE := x86_64-apple-darwin
else
TARGET_TRIPLE := $(UNAME_M)-apple-darwin
endif

MCP_DIR := mcp-server
CORE_DIR := core
APP_DIR := app
CORE_BIN_DIR := $(CORE_DIR)/bin
CORE_DAEMON := $(CORE_BIN_DIR)/core-daemon
KEY_HELPER := $(CORE_BIN_DIR)/key-helper
SIDECAR_DIR := $(APP_DIR)/src-tauri/binaries
SIDECAR_PATH := $(SIDECAR_DIR)/core-daemon-$(TARGET_TRIPLE)
MCP_BIN := $(MCP_DIR)/bin/wx-todo-mcp
GO_BUILD_FLAGS ?= -trimpath
TAURI_FLAGS ?=
UI_AUDIT_PYTHON ?= $(shell for py in "$$(command -v python3 2>/dev/null)" "$(HOME)/anaconda3/bin/python" "$(HOME)/miniconda3/bin/python"; do if [ -n "$$py" ] && [ -x "$$py" ] && "$$py" -c "import playwright" >/dev/null 2>&1; then echo "$$py"; break; fi; done)

.PHONY: help build-core build-mcp build build-app test-core test-mcp test-app test-ops test-ui-visual test-all verify-e2e clean

help:
	@printf '%s\n' \
		'wx-todo-studio build & packaging targets:' \
		'  make build-core    Build core-daemon + key-helper (CGO_ENABLED=0) and Tauri sidecar' \
		'  make build-mcp     Build standalone MCP stdio server (mcp-server/bin/wx-todo-mcp)' \
		'  make build         Build core sidecars + MCP server' \
		'  make build-app     Build sidecars + MCP + Tauri .app/.dmg bundle' \
		'  make test-core     go vet + go test -race for core/' \
		'  make test-mcp      go vet + go test -race for mcp-server/' \
		'  make test-app      pnpm typecheck/test + cargo test for app/' \
		'  make test-ops        Hermetic launchd/MCP-client setup script tests' \
		'  make test-ui-visual  Playwright 7-view visual/DOM regression audit' \
		'  make test-all        Run all Go, frontend, Rust, and ops test suites' \
		'  make verify-e2e    Hermetic end-to-end core-daemon + wx-todo-mcp smoke test' \
		'  make clean         Remove local build artifacts (never user data)'

build-core:
	@command -v go >/dev/null 2>&1 || { echo "error: go toolchain not found" >&2; exit 1; }
	@test -d "$(CORE_DIR)" || { echo "error: $(CORE_DIR)/ not found" >&2; exit 1; }
	@mkdir -p "$(CORE_BIN_DIR)" "$(SIDECAR_DIR)"
	cd "$(CORE_DIR)" && CGO_ENABLED=0 go build $(GO_BUILD_FLAGS) -o bin/core-daemon ./cmd/core-daemon
	cd "$(CORE_DIR)" && CGO_ENABLED=0 go build $(GO_BUILD_FLAGS) -o bin/key-helper ./cmd/key-helper
	cp "$(CORE_DAEMON)" "$(SIDECAR_PATH)"
	chmod +x "$(SIDECAR_PATH)"
	@printf 'Built %s, %s, and Tauri sidecar %s\n' "$(CORE_DAEMON)" "$(KEY_HELPER)" "$(SIDECAR_PATH)"

build-mcp:
	@command -v go >/dev/null 2>&1 || { echo "error: go toolchain not found" >&2; exit 1; }
	@mkdir -p "$(MCP_DIR)/bin"
	cd "$(MCP_DIR)" && CGO_ENABLED=0 go build $(GO_BUILD_FLAGS) -o bin/wx-todo-mcp ./cmd/wx-todo-mcp
	@printf 'Built %s\n' "$(MCP_BIN)"

build: build-core build-mcp

build-app: build-core build-mcp
	@test -d "$(APP_DIR)" || { echo "error: $(APP_DIR)/ not found" >&2; exit 1; }
	cd "$(APP_DIR)" && if [ -f pnpm-lock.yaml ]; then pnpm install --frozen-lockfile; else pnpm install; fi
	cd "$(APP_DIR)" && pnpm exec tauri build $(TAURI_FLAGS)
	@printf 'Tauri .app/.dmg bundles are under %s/src-tauri/target/release/bundle/\n' "$(APP_DIR)"

test-core:
	cd "$(CORE_DIR)" && go vet ./... && go test -race -count=1 ./...

test-mcp:
	cd "$(MCP_DIR)" && go vet ./... && go test -race -count=1 ./...

test-app:
	cd "$(APP_DIR)" && pnpm typecheck && pnpm test
	cargo test --manifest-path "$(APP_DIR)/src-tauri/Cargo.toml"

test-ops:
	bash scripts/test_ops.sh

test-ui-visual:
	@test -n "$(UI_AUDIT_PYTHON)" || { echo "error: no Python interpreter with playwright installed (set UI_AUDIT_PYTHON=...)" >&2; exit 2; }
	cd "$(APP_DIR)" && pnpm build
	"$(UI_AUDIT_PYTHON)" scripts/ui_visual_audit.py

test-all:
	cd "$(CORE_DIR)" && go vet ./... && go test -race -count=1 ./...
	cd "$(MCP_DIR)" && go vet ./... && go test -race -count=1 ./...
	cd "$(APP_DIR)" && pnpm typecheck && pnpm test
	cargo test --manifest-path "$(APP_DIR)/src-tauri/Cargo.toml"
	bash scripts/test_ops.sh
	@printf 'All test suites passed.\n'

verify-e2e: build-core build-mcp
	bash scripts/e2e_verify.sh

clean:
	rm -rf "$(MCP_DIR)/bin" "$(CORE_BIN_DIR)"
	rm -f "$(SIDECAR_PATH)"
	@printf 'Removed local build artifacts (user data untouched).\n'
