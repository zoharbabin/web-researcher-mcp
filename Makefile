.PHONY: build build-fips sync-lenses test test-race test-cover test-e2e test-conformance test-soak test-live test-eval test-geo-eval test-extraction-eval test-relevance-eval test-concurrency test-bench test-fuzz test-python test-python-live \
        lint fmt fmt-check vet vuln sec license-check tools hooks precommit verify clean run dev docker docker-smoke e2e-oauth-docker release version-sync rebuild-local help all \
        gen-python-client check-python-drift harness-467 harness-21 validate-mcpb

BINARY = web-researcher-mcp
VERSION ?= $(shell cat VERSION 2>/dev/null || git describe --tags --always --dirty 2>/dev/null || echo "dev")
LDFLAGS = -ldflags="-s -w -X main.version=$(VERSION)"

# Lint and vuln tools are pinned in go.mod via `tool` directives and invoked
# through `go tool`, so every contributor and CI run uses byte-identical
# versions with zero manual install. See `make tools`.
GOLANGCI = go tool golangci-lint
GOVULN   = go tool govulncheck
GOSEC    = go tool gosec

# gosec tuning (kept signal-only): G104 is excluded repo-wide because
# golangci-lint's errcheck covers unhandled errors more precisely; the tests
# directory is excluded (fixtures legitimately exercise "unsafe" patterns).
# Genuinely-safe production sites carry inline `// #nosec <rule> -- <reason>`.
GOSEC_FLAGS = -exclude=G104 -exclude-dir=tests -quiet

build:
	CGO_ENABLED=0 go build $(LDFLAGS) -o $(BINARY) ./cmd/web-researcher-mcp

build-fips:
	GOFIPS140=latest CGO_ENABLED=0 go build $(LDFLAGS) -o $(BINARY) ./cmd/web-researcher-mcp

# --- Tests ------------------------------------------------------------------

# Default unit/integration tests. Fast; safe to run constantly.
test:
	go test ./...

# Race detector across everything. Run before every push and in CI.
test-race:
	go test -race -count=1 ./...

test-cover:
	go test -coverprofile=coverage.out -covermode=atomic ./...
	go tool cover -html=coverage.out -o coverage.html

# E2E suite drives the real binary over STDIO; needs the `e2e` build tag.
test-e2e:
	go test -tags=e2e -count=1 ./tests/e2e/...

# Official MCP conformance suite against the real binary over HTTP (#921).
# Needs go, node (npx), python3 and curl. The npm package version is pinned in
# scripts/conformance.sh. conformance-baseline.yml lists the scenarios that fail
# only because they need test fixtures this server does not provide; a stale
# entry or an unlisted failure fails the run.
test-conformance:
	scripts/conformance.sh

# Sustained-load soak test (#480): drives the real HTTP binary under moderate
# concurrent load for an extended window and asserts /metrics shows no
# unbounded goroutine/heap growth. Opt-in only (network-free, but deliberately
# excluded from `test-e2e`/CI's required gate by its own build tag) — run
# manually or via the nightly workflow_dispatch job. Override SOAK_DURATION
# (e.g. 45m) and SOAK_WORKERS for a real long-window run; defaults keep a bare
# local invocation short.
test-soak:
	go test -tags="e2e soak" -count=1 -timeout=90m -run TestSoak_SustainedLoad_NoUnboundedGrowth -v ./tests/e2e/...

# Live external-API integration tests (EPO, CrossRef, OpenAlex). Opt-in only:
# they depend on third-party endpoints and are non-deterministic, so they are
# excluded from the default suite and CI. Provide the relevant provider
# credentials in the environment before running.
test-live:
	go test -tags=live -count=1 ./internal/search/...

# Labeled accuracy eval for the trust suite (#180): runs verify_citation +
# audit_bibliography against a curated gold set of fabricated/retracted/real/
# mischaracterized citations and reports precision/recall per signal. Opt-in
# (live, network + CROSSREF_EMAIL); the eval fails on any FALSE POSITIVE
# (mislabeling a legitimate source) — the unacceptable error for a trust tool.
test-eval:
	go test -tags=live -count=1 -v -run TestTrustSuiteAccuracy ./internal/tools/...

# GEO-defense eval suite (arXiv:2607.05217): empirically tests the MCP against
# the paper's documented open-web-search failure modes — hard site: scoping
# vs. soft prompt-steering, fluency-blind domain reputation, claim
# corroboration tallying, and never-fabricate-on-zero-results. Eval 1/5 need a
# live provider so this target carries the `live` tag; they prefer Google
# Custom Search (no rate-limit skips) when GOOGLE_CUSTOM_SEARCH_API_KEY +
# GOOGLE_CUSTOM_SEARCH_ID are set, falling back to keyless DuckDuckGo
# otherwise (see newGeoEvalProvider). Eval 2/3/4 are hermetic and would also
# run under plain `make test`. One target runs the whole suite together for a
# single "does our trust story hold up" check.
# See the suite-level map in internal/tools/geo_eval_reputation_test.go.
test-geo-eval:
	go test -tags=live -count=1 -v -run TestGeoEval ./internal/search/... ./internal/tools/...

# Labeled accuracy eval for scrape_page extraction fidelity (#483): drives the
# real scrape_page tool over a curated gold set of live pages, each labeled
# with key facts that must survive extraction, and reports per-page + aggregate
# recall. Opt-in (live, network required; no API key needed).
test-extraction-eval:
	go test -tags=live -count=1 -v -run TestExtractionFidelity ./internal/tools/...

# Labeled accuracy eval for web_search relevance (#483): drives the real
# search.Provider against a curated gold set of (query, expected-relevant-host)
# pairs and reports whether the top results answer the query. Opt-in (live,
# network required); prefers Google Custom Search when configured, falling
# back to keyless DuckDuckGo otherwise.
test-relevance-eval:
	go test -tags=live -count=1 -v -run TestSearchRelevance ./internal/tools/...

# Concurrency-focused tests (shared-state contention). Always on: they are
# bounded (a few seconds) and only meaningful under -race.
test-concurrency:
	go test -race -count=1 -run 'Concurren|Parallel|Contention' \
		./internal/persist/... ./internal/session/... ./internal/ratelimit/... ./internal/auth/...

test-bench:
	go test -bench=. -benchmem ./tests/benchmark/

# Go native fuzzing (#476) over the untrusted-input parsers: internal/documents
# (PDF/DOCX/PPTX extraction), internal/content's HTML/text sanitizer, and
# internal/scraper's SSRF hostname/IP validator (#499). Each target gets a
# short, CI-friendly fuzztime; run with a longer FUZZTIME locally (e.g. `make
# test-fuzz FUZZTIME=5m`) for a deeper periodic sweep.
FUZZTIME ?= 30s
test-fuzz:
	go test ./internal/documents/... -run=^$$ -fuzz=FuzzParsePDF -fuzztime=$(FUZZTIME)
	go test ./internal/documents/... -run=^$$ -fuzz=FuzzParseDOCX -fuzztime=$(FUZZTIME)
	go test ./internal/documents/... -run=^$$ -fuzz=FuzzParsePPTX -fuzztime=$(FUZZTIME)
	go test ./internal/content/... -run=^$$ -fuzz=FuzzSanitizeHTML -fuzztime=$(FUZZTIME)
	go test ./internal/content/... -run=^$$ -fuzz=FuzzSanitizeText -fuzztime=$(FUZZTIME)
	go test ./internal/scraper/... -run=^$$ -fuzz=FuzzIsBlockedHostname -fuzztime=$(FUZZTIME)
	go test ./internal/scraper/... -run=^$$ -fuzz=FuzzIsPrivateIP -fuzztime=$(FUZZTIME)

# Python client library tests (no binary required — uses a mock HTTP server).
# --cov reports coverage of the generated/hand-written client so gaps are
# visible the same way Go per-package coverage is (#478).
test-python:
	python3 -m pytest tests/python/ --ignore=tests/python/test_live_e2e.py -v --cov=web_researcher_mcp --cov-report=term-missing 2>&1 || python3 -m unittest discover -s tests/python -v

# Python live E2E tests — build the real Go binary, start it, and exercise
# the SDK against real external APIs. Keyless providers (DuckDuckGo, PubMed,
# World Bank, ClinicalTrials.gov) run unconditionally; keyed tests skip when
# their env var is absent. Requires Go on PATH and internet access.
test-python-live:
	python3 -m pytest tests/python/test_live_e2e.py -v

# Regenerate the Python client from the live Go tool schemas.
gen-python-client:
	go run ./cmd/gen-python-client | python3 scripts/gen_python_client.py

# Fail if the generated Python client is stale (use in CI / pre-commit).
check-python-drift:
	go run ./cmd/gen-python-client | python3 scripts/gen_python_client.py --dry-run

# --- Quality gates ----------------------------------------------------------

fmt:
	gofmt -s -w .

# Fail if anything is not gofmt-clean (CI + pre-commit use this).
fmt-check:
	@unformatted=$$(gofmt -s -l $$(git ls-files '*.go')); \
	if [ -n "$$unformatted" ]; then \
		echo "These files are not gofmt-clean (run 'make fmt'):"; \
		echo "$$unformatted"; \
		exit 1; \
	fi

lint:
	$(GOLANGCI) run --timeout=5m

vet:
	go vet ./...

vuln:
	$(GOVULN) ./...

# Go security scanner (command/SQL injection, weak crypto, SSRF sinks, unsafe
# file ops). Complements golangci-lint + CodeQL; tuned to be signal-only.
sec:
	$(GOSEC) $(GOSEC_FLAGS) ./...

# Dependency license policy (permissive only: MIT/Apache-2.0/BSD — see
# docs/SECURITY_AND_COMPLIANCE.md's Dependency Policy). go-licenses can't join
# the `tool` directive block (that would add it as a go.mod `require`), so
# it's version-pinned in the `go run` invocation instead — zero go.mod/go.sum
# footprint. GOROOT and PATH are both pinned to the resolved go.mod toolchain
# to avoid a known go-licenses/Go-toolchain incompatibility: when the running
# `go` binary differs from the toolchain go.mod requires, stdlib packages
# resolve outside GOROOT and go-licenses misreports every one of them as "no
# module info," aborting the check — https://github.com/google/go-licenses/issues/128.
license-check:
	GOROOT="$$(go env GOROOT)"; PATH="$$GOROOT/bin:$$PATH" GOROOT="$$GOROOT" go run github.com/google/go-licenses@v1.6.0 check ./... --disallowed_types=forbidden,restricted

# --- Developer setup --------------------------------------------------------

# Materialize the pinned tools into the build cache (optional; `go tool`
# fetches on first use anyway). Run once after cloning.
tools:
	go mod download
	$(GOLANGCI) version
	$(GOVULN) -version
	$(GOSEC) -version

# Install the repo's git hooks (one command; idempotent).
hooks:
	git config core.hooksPath .githooks
	@echo "Git hooks enabled (.githooks). Pre-commit will run fmt-check + lint on staged Go files."

# --- Aggregate gates --------------------------------------------------------

# Fast pre-commit gate (what the hook runs): formatting + lint + vet + unit tests.
# Deliberately excludes vuln (network) and -race (slow) to keep commits snappy.
precommit: fmt-check vet lint test

# Validate every bundled lens JSON against the schema validator (search.ValidateLens),
# so a malformed/typo'd lens that would silently fail to restrict a search is caught
# in CI rather than at runtime. Exercised via the search package's lens tests.
validate-lenses:
	go test ./internal/search/ -run 'TestBundledLensesValid|TestValidateLens' -count=1

# Regenerate the embedded lens copy from the canonical root lenses/ dir. The
# binary embeds these so lenses work from any CWD / install method (uvx, go
# install). Run after adding/editing a root lens; CI's TestEmbeddedLensesMatchRoot
# fails if the embedded copy drifts from root.
sync-lenses:
	cp lenses/*.json internal/search/lenses_embed/
	@echo "synced $$(ls internal/search/lenses_embed/*.json | wc -l | tr -d ' ') lenses into the embed"

# Validate mcpb/manifest.json against the official mcpb v0.3 schema, checked
# against a fully assembled bundle (via build-mcpb.sh) so the icon-presence
# check is meaningful, not just the bare manifest template. Requires Node
# (npx) to fetch the official @anthropic-ai/mcpb CLI. Run after editing the
# manifest or scripts/build-mcpb.sh.
validate-mcpb:
	bash scripts/validate-mcpb.sh

# Full verification, matching CI. Run before opening a PR.
verify: fmt-check vet lint sec vuln license-check validate-lenses validate-mcpb test-race test-e2e check-python-drift test-python build

# Permanent regression gate for the v1.47.0 Operational Hardening milestone
# (#467). Not part of `verify` — it re-runs lint/sec/vuln plus targeted tests
# already covered there; run manually before cutting a release that touches
# circuit breaker, rate limiter, scraper concurrency, or tenant isolation.
harness-467:
	bash scripts/harness-467.sh

# Permanent regression gate for the v1.48.0 Operational Hardening II
# milestone (#21, build constitution #555). Not part of `verify` — it
# re-runs lint/sec/vuln/fuzz plus targeted tests already covered there; run
# manually before cutting a release that touches per-tenant scrape
# concurrency, browser-pool health, audit hash-chaining, or SSRF validation.
harness-21:
	bash scripts/harness-21.sh

# Permanent regression gate for site_login / site_logout + the cookie vault
# (#241). Not part of `verify`; run manually before releasing changes to the
# cookie vault, cookie injection in the scraper, or the consent bootstrap.
harness-241:
	bash scripts/harness-241.sh

harness-775:
	bash scripts/harness-775.sh

clean:
	rm -f $(BINARY) coverage.out coverage.html

run: build
	./$(BINARY)

dev:
	air

docker:
	docker build -t $(BINARY):$(VERSION) .

# Build the shipped image and validate it serves MCP over HTTP end-to-end
# (initialize + web_search) with PORT set and no stdin — the regression guard
# for the HTTP-lifecycle fix. No API keys (DuckDuckGo zero-config fallback).
docker-smoke:
	bash scripts/docker-smoke.sh $(BINARY):smoke

# Full local e2e pass: HTTPS reverse proxy + throwaway OAuth issuer + the real
# regulated-feature surface (memory/analytics/monitoring) + isolation + GDPR
# export/erasure. Manual only — needs a Docker daemon; not run in CI.
e2e-oauth-docker:
	bash scripts/e2e-oauth-docker.sh

release:
	goreleaser release --snapshot --clean

version-sync:
	bash scripts/sync-version.sh

# Deterministic local rebuild for IRL testing: clears the Go build cache + the
# MCP response cache (NOT sessions/persist personal data), rebuilds from
# scratch, and reinstalls over the binary on PATH using the macOS-SIGKILL-safe
# rm+cp+codesign sequence. Override INSTALL_PATH / CACHE_DIR as needed; pass
# ARGS="--no-install" to build without installing.
rebuild-local:
	bash scripts/rebuild-local.sh $(ARGS)

help:
	@grep -E '^[a-zA-Z0-9_-]+:.*' Makefile | grep -v '^\.PHONY' | sort | \
		awk -F: '{printf "  %-18s\n", $$1}'

all: verify
