VERSION   ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
REVISION  ?= $(shell git rev-parse HEAD 2>/dev/null || echo unknown)
REGISTRY  ?= ghcr.io/leon2003m
BUILD_ARGS = --build-arg VERSION=$(VERSION) --build-arg REVISION=$(REVISION)

.PHONY: help fmt fmt-check vet staticcheck test test-plugin test-firewall fuzz cover lock-python lock-python-shipped lock-python-tools test-image test-deploy test-nightly test-all lint check map build scan clean

help: ## Show targets
	@grep -E '^[a-z-]+:.*## ' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "  %-12s %s\n", $$1, $$2}'

fmt: ## Format Go code
	gofmt -w .

fmt-check: ## Fail if Go code is not formatted
	@out="$$(gofmt -l .)"; if [ -n "$$out" ]; then echo "not formatted:"; echo "$$out"; exit 1; fi

vet: ## go vet
	go vet ./...

staticcheck: ## staticcheck (install: go install honnef.co/go/tools/cmd/staticcheck@latest)
	staticcheck ./...

TESTFLAGS ?=
test: ## Unit and in-process integration tests with the race detector
	go test -race -count=1 $(TESTFLAGS) ./...

test-plugin: ## Open WebUI plugin tests against the real mcp binary (needs python3)
	@bin="$$(mktemp -d)/mcp" && go build -o "$$bin" ./cmd/mcp && \
	  TERMIPLUS_MCP_BIN="$$bin" python3 -I -B integrations/openwebui/test_termiplus_workspaces.py && \
	  python3 -I -B integrations/openwebui/test_update_tool.py; \
	  rc=$$?; rm -rf "$$(dirname "$$bin")"; exit $$rc

test-firewall: ## Unprivileged source identity, firewall and compose hardening regressions
	python3 -I -B test/firewall/test_source_pins.py
	python3 -I -B test/firewall/test_units.py
	python3 -I -B test/firewall/test_policy.py
	python3 -I -B test/firewall/test_boot_guard.py
	python3 -I -B test/firewall/test_docker_version.py
	python3 -I -B test/firewall/test_dns_forwarder.py
	python3 -I -B test/firewall/test_compose.py
	python3 -I -B test/firewall/test_oidc_cookies.py

FUZZTIME ?= 20s
# One target per package per run (go test -fuzz takes a single match).
FUZZ_TARGETS = \
	FuzzReadPacket:./internal/mqtt \
	FuzzParseSize:./internal/config \
	FuzzValidate:./internal/netpolicy \
	FuzzValidateCreate:./internal/sockproxy \
	FuzzValidateVolume:./internal/sockproxy \
	FuzzFilterHomeTar:./internal/sockproxy \
	FuzzTerminalRedirect:./internal/gateway \
	FuzzSplitPolicy:./internal/gateway \
	FuzzReadClientTextFrame:./internal/gateway

fuzz: ## Fuzz every target for FUZZTIME (default 20s) each
	@for t in $(FUZZ_TARGETS); do \
	  name="$${t%%:*}"; pkg="$${t#*:}"; \
	  echo "== $$name ($$pkg, $(FUZZTIME))"; \
	  go test -run='^$$' -fuzz="^$$name$$" -fuzztime=$(FUZZTIME) "$$pkg" || exit 1; \
	done

test-nightly: ## Stub tests for scripts/nightly.sh (idle guard, CI status, merge body, skip counter)
	test/nightly/test_nightly.sh

cover: ## Tests with coverage report
	go test -race -count=1 -coverpkg=./... -coverprofile=coverage.out ./...
	go tool cover -func=coverage.out | tail -1

lock-python: ## Lock deploy/workspace-packages.in into deploy/workspace-packages.lock (needs docker)
	@test -f deploy/workspace-packages.in || { echo "create deploy/workspace-packages.in first (copy deploy/workspace-packages.in.example)"; exit 1; }
	image/lock-python.sh --add deploy/workspace-packages.in --out deploy/workspace-packages.lock

lock-python-shipped: ## Maintainers: regenerate the shipped lock files (needs docker)
	image/lock-python.sh

lock-python-tools: ## Maintainers: refresh image/pip-tools.lock, the pinned lock generator (needs docker)
	image/lock-python.sh --tools

test-image: ## Workspace package scripts (no docker needed)
	test/image/test_workspace_packages.sh
	python3 -I -B test/image/test_desktop_defaults.py
	python3 -I -B test/image/test_desktop_size_patch.py

test-deploy: ## setup-alpha.sh, live-update.sh, install-firewall.sh, release scripts, documented backup download, workflows, test cleanup (stub docker)
	test/deploy/test_setup_alpha.sh
	test/deploy/test_live_update_backup.sh
	test/deploy/test_live_update_cpus.sh
	test/deploy/test_live_update_auth.sh
	test/deploy/test_live_update_firewall.sh
	test/deploy/test_live_update_images.sh
	test/deploy/test_install_firewall.sh
	test/deploy/test_compose_images.sh
	test/deploy/test_release_scripts.sh
	test/deploy/test_integration_cleanup.sh
	test/deploy/test_remote_transfer.sh
	python3 -I -B test/deploy/test_workflows.py
	python3 -I -B test/deploy/test_readme_download.py

lint: fmt-check vet staticcheck ## Go linters
	shellcheck deploy/firewall.sh deploy/install-firewall.sh deploy/live-update.sh deploy/setup-alpha.sh scripts/*.sh deploy/keycloak/add-mcp-admin-client.sh deploy/dns-forwarder/entrypoint.sh test/integration/*.sh test/integration/oidc/*.sh test/integration/owui-browser/*.sh test/mcp-app/run.sh image/start image/start-docker image/agent/agent-setup image/agent/bin/tp-status image/desktop/record-desktop image/lock-python.sh image/build-desktop.sh .github/scripts/*.sh test/image/*.sh test/deploy/*.sh image/desktop/files/usr/local/bin/startxfce4
	hadolint Dockerfile image/Dockerfile deploy/dns-forwarder/Dockerfile image/desktop/Dockerfile docs/examples/workspace-derived.Dockerfile
	actionlint .github/workflows/*.yml .forgejo/workflows/*.yml
	@# Scripts that hosts and tests run directly must stay executable in git.
	@for f in deploy/firewall.sh deploy/install-firewall.sh deploy/live-update.sh scripts/*.sh deploy/setup-alpha.sh deploy/keycloak/add-mcp-admin-client.sh test/integration/*.sh test/integration/oidc/*.sh test/integration/owui-browser/*.sh test/nightly/*.sh .github/scripts/*.sh image/lock-python.sh image/build-desktop.sh test/image/*.sh test/deploy/*.sh; do \
	  git ls-files -s "$$f" | grep -q '^100755' || { echo "$$f is not executable in git (git update-index --chmod=+x $$f)"; exit 1; }; \
	done
	@# The Open Terminal lock must hold the version named in image/Dockerfile.
	@v="$$(sed -n 's/^ARG OPEN_TERMINAL_VERSION=//p' image/Dockerfile)"; \
	  grep -q "^open-terminal==$$v " image/requirements-open-terminal.lock || { echo "image/requirements-open-terminal.lock does not match OPEN_TERMINAL_VERSION=$$v (make lock-python-shipped)"; exit 1; }
	@# Every `path:line (Symbol)` citation in map/ must find its symbol near the cited line.
	python3 -I scripts/check-map-citations.py
	@# map/AGENTS.md and map/routing.md are generated from map/CLAUDE.md (make map).
	@for f in map/AGENTS.md map/routing.md; do \
	  cmp -s map/CLAUDE.md "$$f" || { echo "$$f differs from map/CLAUDE.md (run make map)"; exit 1; }; \
	done

# Both CI workflows run "make lint" and "make test-all"; add a new suite here.
test-all: test test-plugin test-firewall test-image test-deploy test-nightly ## All test suites that need no docker

check: lint test-all ## Everything CI checks on code and config

map: ## Regenerate map/AGENTS.md and map/routing.md from map/CLAUDE.md
	cp map/CLAUDE.md map/AGENTS.md
	cp map/CLAUDE.md map/routing.md

build: ## Build all images locally
	docker build $(BUILD_ARGS) --target gateway   -t $(REGISTRY)/termiplus-gateway:$(VERSION) .
	docker build $(BUILD_ARGS) --target sockproxy -t $(REGISTRY)/termiplus-sockproxy:$(VERSION) .
	docker build $(BUILD_ARGS) --target mcp       -t $(REGISTRY)/termiplus-mcp:$(VERSION) .
	docker build $(BUILD_ARGS) -t $(REGISTRY)/termiplus-terminal:$(VERSION) image/
	image/build-desktop.sh $(REGISTRY)/termiplus-desktop:$(VERSION) $(REGISTRY)/termiplus-terminal:$(VERSION)

scan: ## Secret and vulnerability scans (needs gitleaks, govulncheck, trivy)
	gitleaks detect --redact --config .gitleaks.toml
	govulncheck ./...
	trivy fs --scanners vuln,misconfig,secret --severity HIGH,CRITICAL .

clean: ## Remove local build output
	rm -rf bin dist reports coverage.out
