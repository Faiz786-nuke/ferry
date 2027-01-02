# Run `make check` before a pull request. CI runs these same targets.
SHELL := /bin/bash
COMPOSE := $(shell docker compose version >/dev/null 2>&1 && echo docker compose || echo docker-compose)
export FERRY_TEST_REQUIRED = 1
CONVERTED := orders shop traps links tickets library
CHART_ARGS := control.baseURL=https://x,control.upstreamAllow=a:1,proxy.enabled=true,proxy.projectID=p,proxy.migrationID=m,backup.enabled=true,backup.recipient=r,backup.claim=c,monitoring.rules=true,monitoring.serviceMonitor=true

.PHONY: build demo test-db test-db-stop unit convert e2e ui docs-images model lint vuln chart alerts perf backup-test images scan zap kind check
build: ## all programs, into bin/
	go build -trimpath -o bin/ ./cmd/... ./examples/orders-go
	cd examples/orders-converted && go build -trimpath -o ../../bin/orders-converted .
demo: ## a complete migration on this computer
	./demo/run.sh
test-db: ## the two databases the tests use
	$(COMPOSE) -f test/compose.yaml up -d --wait
test-db-stop:
	$(COMPOSE) -f test/compose.yaml down -v
examples/orders-node/node_modules: examples/orders-node/package-lock.json
	cd examples/orders-node && npm ci --no-audit --no-fund
	touch $@
test/ui/node_modules: test/ui/package-lock.json
	cd test/ui && npm ci --no-audit --no-fund
	touch $@
unit: test-db
	go test -race $$(go list ./... | grep -v /internal/convert)
	go test -race ./internal/convert/target ./internal/convert/trace ./internal/convert/nodejs
convert: test-db ## the converter, with real containers. Takes several minutes
	for i in $$(grep -oE '"[a-z/-]+:[a-z0-9.-]+"' internal/convert/sandbox/sandbox.go | tr -d '"'); do docker image inspect $$i >/dev/null 2>&1 || docker pull -q $$i || exit 1; done
	go test -timeout 40m ./internal/convert ./internal/convert/sandbox
e2e: build test-db examples/orders-node/node_modules ## zero-downtime scenarios
	docker build -t ferry-orders-rust:test examples/orders-rust
	./test/run-e2e.sh
ui: test-db test/ui/node_modules ## accessibility, screen sizes, keyboard
	cd test/ui && npx playwright test
docs-images: test-db test/ui/node_modules ## the pictures in docs/guide.md
	cd test/ui && DOCS_IMAGES="$(CURDIR)/docs/images" npx playwright test docs.spec.js
model: ## every order of events in a database switch
	./docs/model/check.sh $(MODEL)
lint:
	go mod tidy -diff
	golangci-lint run ./...
	for d in $(CONVERTED); do (cd examples/$$d-converted && golangci-lint run --config ../../internal/convert/target/skeleton/golangci.yml ./...) || exit 1; done
	golangci-lint run --build-tags e2e ./test/...
	cmp deploy/monitoring/alerts.yaml deploy/helm/ferry/alerts.yaml
vuln: ## known vulnerabilities in dependencies
	go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...
	for d in $(CONVERTED); do (cd examples/$$d-converted && go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...) || exit 1; [ $$d = links ] || (cd examples/$$d-node && npm audit --audit-level=high) || exit 1; done # Links is an old service on purpose: Fastify 4 gets no more fixes
	cd test/ui && npm audit --audit-level=high
chart:
	helm lint --strict deploy/helm/ferry --set $(CHART_ARGS)
	helm template f deploy/helm/ferry --set $(CHART_ARGS) >/dev/null
alerts:
	docker run --rm --entrypoint promtool -v "$(CURDIR)/deploy/monitoring:/r:ro" -w /r prom/prometheus:v3.5.0 test rules alerts_test.yaml
perf: build test-db ## Ferry may add at most 5 ms at p99
	./test/perf.sh
backup-test: build test-db ## backs up, restores and compares
	./test/backup.sh
images:
	docker build -t ferry:demo .
	docker build -t ferry-backup:test deploy/backup
scan: images
	./test/security.sh images
	./test/security.sh config
	./test/security.sh secrets
zap: ## needs a running demo
	./test/security.sh web
kind: build ## install, upgrade and roll back in a cluster, under load
	./test/kind.sh
check: lint vuln chart alerts unit model convert e2e ui perf backup-test
