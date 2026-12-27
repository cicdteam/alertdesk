GO               ?= go
GOLANGCI_VERSION := v2.16.0
GOLANGCI_IMAGE   := golangci/golangci-lint:$(GOLANGCI_VERSION)
GOFUMPT_VERSION  := v0.7.0
GOVULN_VERSION   := v1.3.0
LOCAL_PREFIX     := github.com/cicdteam/alertdesk

VERSION          ?= $(shell git describe --tags --dirty --always 2>/dev/null || echo dev)
LDFLAGS          := -s -w -X main.version=$(VERSION)

ALERTDESK_TEST_DATABASE_URL ?= postgres://postgres:postgres@127.0.0.1:55432/postgres?sslmode=disable
export ALERTDESK_TEST_DATABASE_URL

# Test fixture, not a secret: the throwaway Samba's domain admin password,
# also in internal/auth/ldap_integration_test.go.
LDAP_TEST_ADMINPASS := Adm1n-Passw0rd!
LDAP_TEST_IMAGE     := smblds/smblds@sha256:af3586e5b73b159556af30b77bb73207cb60253e4281b698c58d6a846a3061f8

# ver_ok VERSION FLOOR: true when VERSION >= FLOOR (sort -V).
ver_ok = [ "$$(printf '%s\n%s\n' "$(2)" "$(1)" | sort -V | head -n1)" = "$(2)" ]

.PHONY: help web web-test web-lint e2e e2e-all e2e-reset image chart-lint build test test-race test-integration fmt vet lint vuln clean db-up db-down ldap-up ldap-down dev-up dev-down

help: ## Show this help
	@awk 'BEGIN {FS = ":.*## "} /^[a-zA-Z0-9_-]+:.*## / {printf "  %-14s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

web: ## Build the web UI into web/dist, which make build embeds
	cd web && npm ci && npm run build

web-test: web/node_modules/.package-lock.json ## Run the web UI tests
	cd web && npm test

web-lint: web/node_modules/.package-lock.json ## Lint and type-check the web UI
	cd web && npm run lint

# The image tag drops the v of a release tag (v0.1.0 -> 0.1.0), like the chart's appVersion.
IMAGE_TAG := $(patsubst v%,%,$(VERSION))

image: ## Build the container image alertdesk:$(IMAGE_TAG)
	docker build --build-arg VERSION=$(VERSION) -t alertdesk:$(IMAGE_TAG) .

CHART := deploy/helm/alertdesk
# Schemas of the ServiceMonitor and VMServiceScrape custom resources.
CRD_SCHEMAS := https://raw.githubusercontent.com/datreeio/CRDs-catalog/main/{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json

chart-lint: ## Lint the Helm chart and check its manifests (needs helm, kubeconform)
	helm dependency build $(CHART)
	helm lint $(CHART) -f $(CHART)/ci/full-values.yaml
	helm template alertdesk $(CHART) -f $(CHART)/ci/full-values.yaml | kubeconform -strict -summary -kubernetes-version 1.30.0 \
	  -schema-location default -schema-location '$(CRD_SCHEMAS)'
	@# Metrics off by default: no port anywhere and the app's metrics server off.
	@out=$$(helm template alertdesk $(CHART) --set config.auth.mode=none); \
	  ! echo "$$out" | grep -q 9090 || { echo "metrics port rendered with metrics.enabled false"; exit 1; }; \
	  echo "$$out" | grep -q 'metrics_listen: ""' || { echo "metrics_listen not emptied"; exit 1; }
	@helm template alertdesk $(CHART) -f $(CHART)/ci/full-values.yaml -s templates/configmap.yaml | grep -q 'metrics_listen: :9090' || { echo "metrics_listen not set"; exit 1; }
	@if out=$$(helm template alertdesk $(CHART) --set config.auth.mode=none --set metrics.serviceMonitor.enabled=true 2>&1); then echo "scrape object without metrics.enabled rendered"; exit 1; fi; \
	  echo "$$out" | grep -q 'needs metrics.enabled' || { echo "$$out"; exit 1; }
	@# Scrape objects only on request; both may be on.
	@for k in ServiceMonitor VMServiceScrape; do \
	  helm template alertdesk $(CHART) -f $(CHART)/ci/full-values.yaml | grep -q "^kind: $$k" || { echo "$$k not rendered"; exit 1; }; \
	  ! helm template alertdesk $(CHART) --set config.auth.mode=none | grep -q "^kind: $$k" || { echo "$$k rendered by default"; exit 1; }; \
	done
	@# The chart's own Secret must not take the name docs/install.md gives existingSecret.
	@dup=$$(helm template alertdesk $(CHART) -f $(CHART)/ci/full-values.yaml | grep -A1 'secretRef:' | grep 'name:' | sort | uniq -d); \
	  if [ -n "$$dup" ]; then echo "envFrom lists a Secret twice: $$dup"; exit 1; fi
	@# readyz pings the database for up to 2 s: the probe must wait longer.
	@helm template alertdesk $(CHART) -f $(CHART)/ci/full-values.yaml -s templates/deployment.yaml | grep -A3 'readinessProbe:' | grep -q 'timeoutSeconds: 3' || { echo "readiness timeout not above 2 s"; exit 1; }
	@# The metrics port (no auth) stays off the Service that service.type may expose.
	@! helm template alertdesk $(CHART) -f $(CHART)/ci/full-values.yaml -s templates/service.yaml | grep -q 9090 || { echo "metrics port on the main Service"; exit 1; }
	@# Spread over nodes only when topologySpread.maxSkew is set.
	@helm template alertdesk $(CHART) -f $(CHART)/ci/full-values.yaml -s templates/deployment.yaml | grep -q 'maxSkew: 2' || { echo "topologySpread.maxSkew not rendered"; exit 1; }
	@! helm template alertdesk $(CHART) --set config.auth.mode=none -s templates/deployment.yaml | grep -q topologySpreadConstraints || { echo "spread constraint rendered by default"; exit 1; }
	@helm template alertdesk $(CHART) -f $(CHART)/ci/full-values.yaml -s templates/ingress.yaml | grep -q 'cert-manager.io/cluster-issuer: letsencrypt' || { echo "ingress.annotations not rendered"; exit 1; }
	@if out=$$(helm template alertdesk $(CHART) 2>&1); then echo "rendered without config"; exit 1; fi; \
	  echo "$$out" | grep -q 'set config' || { echo "$$out"; exit 1; }
	@# The bundled Postgres: off by default; on, alertdesk gets its address and password.
	@! helm template alertdesk $(CHART) --set config.auth.mode=none | grep -q postgres || { echo "postgres rendered by default"; exit 1; }
	helm template alertdesk $(CHART) -f $(CHART)/ci/postgres-values.yaml | kubeconform -strict -summary -kubernetes-version 1.30.0
	@out=$$(helm template alertdesk $(CHART) -f $(CHART)/ci/postgres-values.yaml); \
	  for want in 'database_url: postgres://alertdesk@alertdesk-postgres:5432/alertdesk?' 'name: PGPASSWORD'; do \
	    echo "$$out" | grep -q "$$want" || { echo "postgres.enabled: no $$want"; exit 1; }; \
	  done; \
	  ! echo "$$out" | grep -q 'imagePullPolicy: Always' || { echo "Postgres cannot restart while its registry is down"; exit 1; }; \
	  echo "$$out" | grep -q 'image: docker.io/postgres:18\.' || { echo "another major version of Postgres does not start on the data of installed releases"; exit 1; }
	@# Only the pods of alertdesk may connect to it.
	@out=$$(helm template alertdesk $(CHART) -f $(CHART)/ci/postgres-values.yaml -s templates/networkpolicy-postgres.yaml); \
	  for want in 'kind: NetworkPolicy' 'app.kubernetes.io/name: postgres' 'app.kubernetes.io/name: alertdesk' 'port: postgresql'; do \
	    echo "$$out" | grep -q "$$want" || { echo "postgres.enabled: no $$want in the NetworkPolicy"; exit 1; }; \
	  done
	@! helm template alertdesk $(CHART) --set config.auth.mode=none | grep -q '^kind: NetworkPolicy' || { echo "NetworkPolicy rendered without postgres.enabled"; exit 1; }
	@helm template alertdesk $(CHART) -f $(CHART)/ci/postgres-values.yaml --set postgres.auth.username=,postgres.auth.database= | \
	  grep -q 'database_url: postgres://postgres@alertdesk-postgres:5432/postgres?' || { echo "database_url does not follow the defaults of the Postgres chart"; exit 1; }
	@for bad in 'postgres.auth.password=' 'config.database_url=postgres://db' 'postgres.enabled=null' 'postgres.fullnameOverride=alertdesk'; do \
	  if out=$$(helm template alertdesk $(CHART) -f $(CHART)/ci/postgres-values.yaml --set "$$bad" 2>&1); then echo "rendered with $$bad"; exit 1; fi; \
	  echo "$$out" | grep -q 'postgres.enabled' || { echo "$$out"; exit 1; }; \
	done

DEV_COMPOSE := docker compose -f deploy/dev/compose.yaml
# Throwaway LDAPS certificates, made once on first use and kept out of git.
TEST_CERTS := internal/auth/testdata/key.pem

# Each run starts on an empty database: alertdesk-e2e migrates it at start
# and serves only after that.
e2e-reset:
	$(DEV_COMPOSE) stop alertdesk-e2e
	$(DEV_COMPOSE) exec -T postgres dropdb -U postgres --if-exists alertdesk_e2e
	$(DEV_COMPOSE) exec -T postgres createdb -U postgres alertdesk_e2e
	$(DEV_COMPOSE) start alertdesk-e2e
	@for i in $$(seq 30); do curl -fs -o /dev/null http://127.0.0.1:$${ALERTDESK_E2E_PORT:-8082}/readyz && exit 0; sleep 1; done; \
	  echo "alertdesk-e2e is not ready after 30 s: $(DEV_COMPOSE) logs alertdesk-e2e"; exit 1

e2e: web/node_modules/.package-lock.json e2e-reset ## Run the browser tests against the dev stack's alertdesk-e2e, emptied first (needs make dev-up)
	cd web && npx playwright install chromium && npm run e2e -- --project=chromium

e2e-all: web/node_modules/.package-lock.json e2e-reset ## The same plus the login in WebKit, Safari's engine, in the Playwright image, as CI does
	docker run --rm --network host --user $$(id -u):$$(id -g) -e HOME=/tmp \
	  -e ALERTDESK_E2E_PORT -e AM_E2E_PORT -e ALERTDESK_PORT -e ALERTDESK_B_PORT \
	  -v $(CURDIR)/web:/web -w /web \
	  mcr.microsoft.com/playwright:v$$(node -p "require('./web/node_modules/playwright/package.json').version")-noble \
	  npx playwright test

# npm ci writes node_modules/.package-lock.json: reinstall when the lockfile changes.
web/node_modules/.package-lock.json: web/package-lock.json
	cd web && npm ci

build: ## Build static binary into ./bin/alertdesk
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o bin/alertdesk ./cmd/alertdesk

test: ## Run unit tests (Postgres tests need make db-up)
	$(GO) test ./...

# -count=1: Go does not know that a result depends on the database.
test-race: ## Run unit tests with -race
	$(GO) test -race -count=1 ./...

test-integration: $(TEST_CERTS) ## Run the LDAP integration test (needs make ldap-up)
	ALERTDESK_TEST_LDAP_URL=ldaps://127.0.0.1:50636 $(GO) test -race -count=1 ./internal/auth/

fmt: ## Format with gofumpt + goimports (local binary if new enough)
	@v=$$(gofumpt --version 2>/dev/null | awk '{print $$1}'); \
	if [ -n "$$v" ] && $(call ver_ok,$$v,$(GOFUMPT_VERSION)); then gofumpt -l -w .; \
	else $(GO) run mvdan.cc/gofumpt@$(GOFUMPT_VERSION) -l -w .; fi
	@if command -v goimports >/dev/null 2>&1; then goimports -local $(LOCAL_PREFIX) -l -w .; \
	else $(GO) run golang.org/x/tools/cmd/goimports@latest -local $(LOCAL_PREFIX) -l -w .; fi

vet: ## go vet all packages
	$(GO) vet ./...

lint: ## golangci-lint (local if new enough, otherwise pinned docker image)
	@v=$$(golangci-lint version 2>/dev/null | sed -n 's/.*has version \([0-9][0-9.]*\).*/v\1/p'); \
	if [ -n "$$v" ] && $(call ver_ok,$$v,$(GOLANGCI_VERSION)); then \
	  echo ">> using local golangci-lint $$v"; golangci-lint run --timeout 5m; \
	else \
	  echo ">> using docker $(GOLANGCI_IMAGE)"; \
	  docker run --rm -v $(CURDIR):/app -w /app $(GOLANGCI_IMAGE) golangci-lint run --timeout 5m; \
	fi

vuln: ## Scan for known vulnerabilities via govulncheck (local if new enough)
	@v=$$(govulncheck -version 2>/dev/null | sed -n 's/.*govulncheck@\(v[0-9.]*\).*/\1/p'); \
	if [ -n "$$v" ] && $(call ver_ok,$$v,$(GOVULN_VERSION)); then govulncheck ./...; \
	else $(GO) run golang.org/x/vuln/cmd/govulncheck@$(GOVULN_VERSION) ./...; fi

db-up: ## Start a throwaway Postgres for tests on 127.0.0.1:55432
	docker run -d --name alertdesk-pg -e POSTGRES_PASSWORD=postgres -p 127.0.0.1:55432:5432 postgres:18

db-down: ## Remove the test Postgres
	docker rm -f alertdesk-pg

ldap-up: $(TEST_CERTS) ## Start a throwaway Samba AD (realm EXAMPLE.TEST) for tests on ldaps://127.0.0.1:50636
	docker run -d --name alertdesk-ldap \
	  -e REALM=EXAMPLE.TEST -e DOMAIN=EXAMPLE -e ADMINPASS='$(LDAP_TEST_ADMINPASS)' \
	  -v $(CURDIR)/deploy/ldap-test/10-tls.sh:/entrypoint.d/10-tls.sh:ro \
	  -v $(CURDIR)/internal/auth/testdata:/certs:ro \
	  -p 127.0.0.1:50636:636 $(LDAP_TEST_IMAGE)

ldap-down: ## Remove the test Samba AD
	docker rm -f alertdesk-ldap

dev-up: $(TEST_CERTS) ## Start the dev stack (2 alertdesk and the tests' one, 2 Alertmanagers and the tests' one, Postgres, demo alerts)
	$(DEV_COMPOSE) up -d --build --remove-orphans
	@# A running Alertmanager keeps its config: SIGHUP reloads an edited deploy/dev/alertmanager*.yml.
	$(DEV_COMPOSE) kill -s SIGHUP am-a am-b am-e2e
	@echo "alertdesk: http://127.0.0.1:$${ALERTDESK_PORT:-8080}, login oncall / Onc4ll-Passw0rd! (alerts start within about 3 minutes)"
	@deploy/dev/cluster.sh up

dev-down: ## Stop the dev stack and drop its data
	$(DEV_COMPOSE) --profile '*' down -v --remove-orphans

$(TEST_CERTS):
	sh internal/auth/testdata/gen.sh

clean: ## Remove build outputs
	rm -rf bin coverage.out
