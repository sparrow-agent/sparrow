.DEFAULT_GOAL := help

PKG ?= ./...
ARGS ?=

.PHONY: help dev build build-dmg poc poc-race test test-race vet fmt fmt-check tidy-check check-arch check clean

help: ## Show available targets
	@awk 'BEGIN { FS = ":.*## "; printf "Usage: make <target>\n\nTargets:\n" } /^[a-zA-Z0-9_-]+:.*## / { printf "  %-16s %s\n", $$1, $$2 }' Makefile
	@printf '\nExamples:\n'
	@printf '  make dev\n'
	@printf '  make poc ARGS="--tab=p1"\n'
	@printf '  make test-race PKG=./core/...\n'

dev: ## Launch sparrow-desktop in dev mode via locked mygo tool
	go tool mygo dev

build: ## Build bin/sparrow-desktop binary
	mkdir -p bin
	go build -o bin/sparrow-desktop ./cmd/sparrow-desktop

build-dmg: ## Build local ad-hoc signed Sparrow.app and .dmg via locked mygo tool
	go tool mygo build

poc: ## Run the reusable Stage 0 MyGo PoC suite (pass ARGS="--tab=p1..p5")
	go run ./cmd/mygo-poc $(ARGS)

poc-race: ## Run the PoC suite with the Go race detector
	go run -race ./cmd/mygo-poc $(ARGS)

test: ## Run tests; optionally set PKG=./path/to/package
	go test $(PKG)

test-race: ## Run tests with the race detector
	go test -race $(PKG)

vet: ## Run go vet; optionally set PKG=./path/to/package
	go vet $(PKG)

fmt: ## Format Go source files
	gofmt -w .

fmt-check: ## Check Go formatting without changing files
	@unformatted="$$(gofmt -l .)" || { echo "gofmt failed." >&2; exit 1; }; \
	if [ -n "$$unformatted" ]; then \
		echo "The following files need gofmt:" >&2; \
		echo "$$unformatted" >&2; \
		echo "Run 'make fmt'." >&2; \
		exit 1; \
	fi

tidy-check: ## Check go.mod and go.sum without changing files
	@if ! go mod tidy -diff; then \
		echo "go.mod or go.sum is not tidy; run 'go mod tidy'." >&2; \
		exit 1; \
	fi

check-arch: ## Enforce zero MyGo imports in core/
	@deps="$$(go list -deps ./core/...)" || exit 1; \
	if printf '%s\n' "$$deps" | grep -E '^github\.com/egoist/mygo(/|$$)'; then \
		echo "ERROR: core/ must not depend on github.com/egoist/mygo" >&2; \
		exit 1; \
	fi

check: fmt-check tidy-check check-arch vet test-race ## Run all pre-commit checks

clean: ## Remove local build and packaging artifacts
	rm -rf bin dist build

.PHONY: mygo-vet release-check release-snapshot

mygo-vet: ## Check native UI usage
	go tool mygo vet

release-check: ## Test release guards and validate metadata
	jq -e '.name and .slug and .identifier and .version and .main and .updates.publicKey and .out == "dist"' mygo.json >/dev/null
	bash scripts/extract-release-notes_test.sh
	bash scripts/extract-release-notes.sh "v$$(jq -r .version mygo.json)" >/dev/null
	python3 -B -m unittest discover -s scripts -p 'test_*.py'

release-snapshot: ## Build and verify a local unsigned-update snapshot
	bash scripts/release-build.sh --snapshot --platform darwin/arm64
	bash scripts/check-terminal-bundle.sh
