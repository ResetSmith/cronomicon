# Cronomicon backend — developer tasks.
# The build is OpenAPI-first (T5): openapi.yaml is the single source of truth.
# Backend spec-drift is guarded by `make verify` (go test): the spec-conformance
# tests (internal/api/spec_conformance_test.go) + the two-copy byte-identity check
# (internal/api/openapi_mirror_test.go), plus the frontend `npm run gen`. The
# oapi-codegen `generate` target was removed (CC.26 / CC-D5): oapi-codegen v2 can't
# parse the OpenAPI 3.1 spec (upstream #373), so it produced no usable output — a
# broken-but-advertised CI gate is worse than none.

BIN          := bin/cronomicon

# Build metadata stamped into the binary (mirrors the Dockerfile B.1 ldflags).
# VERSION prefers an exact tag; falls back to the version const in main.go so
# feature branches (which are never tagged) show the correct current version
# rather than the last reachable tag (e.g. v0.26.0 when source says 0.36.5).
VERSION    ?= $(shell git describe --tags --exact-match 2>/dev/null \
               || sed -n 's/^[[:space:]]*version[[:space:]]*=[[:space:]]*"\([^"]*\)".*/\1/p' \
                    cmd/cronomicon/main.go | head -1)
COMMIT     ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
BUILD_DATE ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS    := -X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.buildDate=$(BUILD_DATE)

.PHONY: all build run dev stop test test-fast vet vuln lint tidy verify clean deadcode installer-check images

# Local preview DB — kept outside /tmp so it survives reboots. The directory is
# created on first use by the run/dev recipes below.
DEV_DB ?= $(HOME)/.local/share/cronomicon/cronomicon-dev.db

# Optional env file that `make run` sources if present (e.g. the compose stack's
# cronomicon.env, or any KEY=value file). The binary itself has no .env autoloading
# — it reads only the process environment — so this is how `make run` picks up
# things like CRONOMICON_TRUSTED_PROXIES. Override with `make run ENV_FILE=path`.
ENV_FILE ?= cronomicon.env

all: build

build:
	CGO_ENABLED=1 go build -ldflags="$(LDFLAGS)" -o $(BIN) ./cmd/cronomicon

# Stop any cronomicon instance left over from a previous make run/dev. Without
# this, a stale process keeps port 8080 and the new instance dies with
# "bind: address already in use" — while the browser silently keeps talking
# to the OLD binary (stale code, NetworkErrors on restart).
stop:
	-@pkill -f "$(BIN)" 2>/dev/null; sleep 0.5; true

# Local run on a writable DB path (the prod default /var/lib/cronomicon is the
# container's mounted volume and needs root to create on a dev box). This is a
# developer convenience only — production runs the binary directly with its own
# env. Sources $(ENV_FILE) if present (default cronomicon.env) so a trusted-header
# config can boot; heads-up that file targets the compose stack (KEK file path,
# cookie-secure, proxy CIDRs), so prefer `make dev` for a no-proxy local preview.
# Without an env file and without OIDC/dev-auth, login is disabled.
run: build stop
	@mkdir -p $(dir $(DEV_DB))
	@set -a; \
		if [ -f "$(ENV_FILE)" ]; then echo ">> loading env from $(ENV_FILE)"; . "./$(ENV_FILE)"; fi; \
		set +a; \
		CRONOMICON_DB_PATH=$(DEV_DB) ./$(BIN)

# Local preview: dev-login bypass + demo seed, on a writable DB path. Browse the
# UI before SSO/GitLab are wired up. NEVER use these flags in production.
dev: build stop
	@mkdir -p $(dir $(DEV_DB))
	CRONOMICON_DEV_AUTH=true CRONOMICON_DEV_SEED=true CRONOMICON_COOKIE_SECURE=false \
	CRONOMICON_DB_PATH=$(DEV_DB) ./$(BIN)

# -race is the gate (there is no CI: `make verify` is the gate). It is ~2-3x
# slower on the internal/db and internal/api suites; that is the price of the
# local gate telling the truth. This tree has ~30 non-test goroutine launch
# sites, 20 mutexes, 14 tickers and a bounded-parallelism workflow engine —
# races here surface as mis-dispatched runs, so they must not wait for a review.
# Use `make test-fast` for the inner loop.
# -timeout raises go test's 10-minute default per package: under -race,
# internal/api alone took 561 s on 2026-10-29, and a busy machine pushed it
# past 600 s, so the gate failed with nothing wrong.
test:
	go test -race -timeout 20m ./...

# Inner-loop convenience: no -race, so it is NOT the gate. `make verify` is.
test-fast:
	go test ./...

vet:
	go vet ./...

# GM-1 found nine advisories reachable from our code (x/crypto ssh + go-git)
# that had gone unnoticed because nothing ever ran this. Deliberately NOT part
# of `verify`: it fetches the vulnerability DB from vuln.go.dev, and `verify`
# must work on an air-gapped build box. It is a pre-release checklist step.
vuln:
	go run golang.org/x/vuln/cmd/govulncheck@latest ./...

# Advisory, not a gate (DD-4): unreachable Go with the test suite counted as
# roots. Read a symbol before deleting it — build tags and reflection produce
# false positives. Without -test it also lists what only tests call: the fakes,
# rowgolden, and five kept on purpose, each saying why (2.7.3). Needs network the first time (module download).
deadcode:
	go run golang.org/x/tools/cmd/deadcode@latest -test ./...

# GM-4. Reports the FULL backlog (~168 findings at introduction); pass
# --new-from-rev to see only what a change touches. A survey tool, not a gate.
# Not in `verify` for the same reason as `vuln`: it fetches the tool.
lint:
	go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.13.1 run --timeout=15m ./...

tidy:
	go mod tidy

# runner-install.sh has no Go test: its safety net is deploy/runner-install-check.sh
# (flag validation, the install layout, the unit it renders, the reference unit).
# It needs no root and creates nothing: every refusal it checks happens before
# the installer's root gate. Part of `verify` since 2.3.1. Until then it ran
# only when someone remembered, and the installer is where the RHEL 8 unit line
# and the limit flags live. Quiet when it passes; each failing check is named.
installer-check:
	@bash deploy/runner-install-check.sh >/dev/null && echo "runner-install-check: all checks passed"

# Full local gate, mirrors CI (vet + the installer's checks + race-enabled tests
# + build). Network-free: `make vuln` is separate on purpose — see above.
verify: tidy vet installer-check test build

# The four published images, built from the repository root with the build
# arguments the tag workflow passes (.github/workflows/publish-images.yml), and
# each one run once to say its version. Nothing else builds a Dockerfile before
# a release: the workflow runs on a tag and `verify` cannot (it must work with
# no docker and no network), so a Dockerfile change was first built BY the tag.
# Run this before tagging a release that touches a Dockerfile, the agent or the
# frontend. The tags are local (<image>:<version>-local); nothing is pushed.
#
#   make images                      # all four
#   make images IMAGES=runner        # server | runner | runner-fat | validate, space-separated
#   make images DOCKER="sudo docker"
#
# The fat image is the long one (it installs ansible).
DOCKER    ?= docker
IMAGE_TAG ?= $(VERSION)-local
IMAGES    ?= server runner runner-fat validate
image_name_server     := cronomicon
image_name_runner     := cronomicon-runner
image_name_runner-fat := cronomicon-runner-fat
image_name_validate   := cronomicon-validate
image_file_server     := Dockerfile
image_file_runner     := Dockerfile.runner
image_file_runner-fat := Dockerfile.runner.fat
image_file_validate   := Dockerfile

images:
	@for i in $(IMAGES); do \
	  case "$$i" in \
	    server)     name=$(image_name_server);     file=$(image_file_server);     target=""; run="version" ;; \
	    runner)     name=$(image_name_runner);     file=$(image_file_runner);     target=""; run="version" ;; \
	    runner-fat) name=$(image_name_runner-fat); file=$(image_file_runner-fat); target=""; run="version" ;; \
	    validate)   name=$(image_name_validate);   file=$(image_file_validate);   target="--target validate"; run="cronomicon version" ;; \
	    *) echo "images: unknown image '$$i' (server, runner, runner-fat, validate)" >&2; exit 2 ;; \
	  esac; \
	  echo ">> building $$name:$(IMAGE_TAG) from backend/$$file $$target"; \
	  $(DOCKER) build -f "$$file" $$target \
	    --build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) --build-arg BUILD_DATE=$(BUILD_DATE) \
	    -t "$$name:$(IMAGE_TAG)" .. || exit 1; \
	  said=$$($(DOCKER) run --rm "$$name:$(IMAGE_TAG)" $$run) || { echo "images: $$name:$(IMAGE_TAG) built but does not run" >&2; exit 1; }; \
	  echo ">> $$name:$(IMAGE_TAG) says: $$said"; \
	done

clean:
	rm -rf bin
