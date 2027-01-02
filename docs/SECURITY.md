# Security Architecture

Your research stays private and your infrastructure stays protected. This document describes how the server defends against the threats specific to AI-powered web research.

## Threat Model

This server operates in a unique threat environment:
1. It fetches arbitrary URLs from the internet on behalf of an LLM
2. Scraped content is returned to the LLM which may interpret it as instructions (indirect prompt injection)
3. Multiple users/agents may share a single server instance (multi-tenancy)
4. The server holds API keys with billing implications (cost abuse)

## Defense Layers

### Layer 1: SSRF Protection

Server-Side Request Forgery is the highest-severity risk for a scraping server.

**Implementation:** Custom `DialContext` on `http.Transport` — see `internal/scraper/ssrf.go`.

**Through a proxy:** when the machine has a proxy (`internal/netenv`), the proxy resolves and dials the target, so the server checks each request, including every redirect, before it hands it over. The name is first reduced to the form the proxy will read (Unicode look-alikes, trailing dots), then blocked hostnames, private addresses and non-canonical IPv4 forms are refused. Private IPs, single-label names and internal-suffix names are never proxied, so the dial-time guard covers them. Names in `NO_PROXY` connect directly too, under the same guard. On the proxied route the proxy resolves the name, so the proxy's own egress rules decide which addresses it may reach.

**Certificates:** the OS store plus CA files named by the environment (see `docs/DEPLOYMENT.md`, Corporate Networks). Anyone who can set the server's environment can add a trusted CA or a proxy.

**Browser tier:** Chromium dials on its own, so the headless browsers (page scrapes and signed-in profile scrapes) send everything, loopback included, to a proxy inside the server (`internal/scraper/egress.go`). It applies the same dial-time rules as the HTTP tiers, so the address is pinned and WebSockets are covered, and it follows the machine's proxy settings. Over HTTP every scrape gets a fresh browser context, which is destroyed when it ends, so callers share no cookies or cache. Over STDIO, where there is one user, scrapes share a context and its warm connections. A scrape that carries saved cookies always gets its own. If the filtering proxy cannot start, the browser tier is not used. Documents are also checked before they load, for `ALLOWED_DOMAINS` and a clear error, in frames that run in another process too. WebRTC may not go around the proxy. QUIC, popups, shared workers and page preloading (speculation rules, `<link rel="prerender">`) are off, and page scrapes cannot register service workers.

- The proxy listens on `127.0.0.1` and needs a random password held in memory, so other local programs cannot use it.
- For a site where the machine's proxy asks for a sign-in the server cannot do (NTLM, Kerberos), and that proxy is the first route the settings give for the site, the browser signs in to it by itself and sends everything through it, so the proxy's egress rules apply. Each request is also checked before it is sent, including those of workers and of frames in another process. A frame that cannot be given its checks is not run, and the page is not read. A WebSocket or a WebRTC connection cannot be checked that way, so on this route a WebSocket is given a dead-end route and never connects, and pages have no WebRTC. A service worker's requests are not checked with its page's either, so on this route none is registered, and one that a saved sign-in profile already holds is passed by and does not start. A request that the machine's settings send another way (`NO_PROXY`, a PAC rule) is not made. Only a sign-in asked for the page's own host and port counts (port 443 too for a plain `http://` address, which a browser may upgrade by itself; the page is then opened at its `https://` address), so a redirect to such a site does not move a page off the filtering proxy. Other sites keep going through the filtering proxy. The list of such sites is dropped when the network settings change.
- The visible `site_login` window is driven by the user and connects by itself.

**Cloud-proxy tiers:** The Jina and Exa tiers never dial the target themselves, so the dial-time guard cannot see it. Both call `guardCloudProxy` first and skip any non-public host, even when `ALLOW_PRIVATE_IPS=true`. The URL is never sent to the third party.

**Internet Archive requests:** Save Page Now (`archive_source`) and the Wayback availability lookup (link verification) dial `web.archive.org`, so the dial-time guard cannot see the target either. Both call `scraper.GuardArchiveTarget` first and refuse internal targets, even when `ALLOW_PRIVATE_IPS=true`. Details: `internal/scraper/ssrf.go`.

The approach:
1. Check hostname against blocklist (cloud metadata endpoints)
2. Resolve DNS
3. Validate ALL resolved IPs against private/reserved ranges
4. Connect directly to the resolved IP (prevents DNS rebinding)
5. Re-validate on each redirect hop (max 10 redirects)

**Blocked IP Ranges:**

| Range | Reason |
|-------|--------|
| `127.0.0.0/8` | Loopback |
| `10.0.0.0/8` | RFC 1918 private |
| `172.16.0.0/12` | RFC 1918 private |
| `192.168.0.0/16` | RFC 1918 private |
| `169.254.0.0/16` | Link-local / cloud metadata (AWS, GCP, Azure IMDS) |
| `100.64.0.0/10` | Carrier-grade NAT |
| `0.0.0.0/8` | Current network |
| `192.0.0.0/24` | IETF protocol assignments |
| `192.0.2.0/24`, `198.51.100.0/24`, `203.0.113.0/24` | Documentation |
| `198.18.0.0/15` | Benchmark testing. Allowed for hostnames only when the network answers public names from this range (tunnel placeholder DNS). |
| `224.0.0.0/4` | Multicast |
| `240.0.0.0/4` | Reserved |
| `::1/128` | IPv6 loopback |
| `fc00::/7` | IPv6 ULA |
| `fe80::/10` | IPv6 link-local |
| `ff00::/8` | IPv6 multicast |
| `::/128` | IPv6 unspecified |

**Blocked Hostnames:**

Matched case-insensitively as an exact hostname or a dot-bounded suffix, so `svc.cluster.local` matches `foo.svc.cluster.local` but NOT `svc.cluster.local.evil.com` (a different registrable domain). See `blockedHostnames` and `isBlockedHostname` in `internal/scraper/ssrf.go`.

- `metadata.google.internal` (GCP IMDS)
- `metadata.azure.com` (Azure IMDS)
- `metadata.tencentyun.com` (Tencent Cloud IMDS)
- `169.254.169.254` (AWS / Azure / GCP / DigitalOcean / OpenStack link-local)
- `192.0.0.192` (Oracle Cloud metadata)
- `100.100.100.200` (Alibaba Cloud metadata)
- `instance-data`
- `kubernetes.default.svc` (in-cluster API server)
- `svc.cluster.local` (any in-cluster service, matched as a suffix)

**DNS Rebinding Prevention:**
- Resolve once, connect to the resolved IP directly
- Re-validate on every redirect hop
- Max redirect depth: 10

**Configuration:**
- `ALLOW_PRIVATE_HOSTS=wiki.corp.example,*.intranet.example`: the named internal sites may resolve to private addresses. They open only to a request that starts on a listed host: a public page cannot lead there by redirect, frame, script or WebSocket. A listed page does not lend that reach to a public one: a redirect is judged by the hop before it, and in the browser a page that started on a listed host loads no public document, as a frame or as the page itself. Link-local and cloud metadata addresses stay refused, and listed hosts are never sent to Jina, Exa, BrandFetch or the Internet Archive. A tool opens a listed host only for a URL the caller gives: a link in a search result, a paper record or an archive's answer does not open one, unless the search engine is itself on a listed host and answered from a listed host (an answer its redirect brought from elsewhere is refused). List only names whose DNS you control. An entry that is not a host name, an IP or `*.domain` stops the server at startup
- `ALLOW_PRIVATE_IPS=true`: opens every private address. For local development only
- `ALLOWED_DOMAINS=a.com,b.com`: page scrapes read only these sites and their subdomains. Redirects, scripted navigation and frames that leave the list are refused, and the cloud extraction tiers (Jina, Exa) are off. The list covers the pages a scrape opens. Search providers and source APIs are chosen by their own settings, and a listed page still loads its own scripts and images

---

### Layer 2: Authentication & Authorization (HTTP Transport)

**OAuth 2.1 Resource Server**

```
Client → [Authorization: Bearer <token>] → MCP Server
                                              │
                                              ▼
                                      ┌──────────────┐
                                      │ Validate JWT │
                                      │ - Signature  │
                                      │ - iss, aud   │
                                      │ - exp, nbf   │
                                      │ - scope      │
                                      └──────┬───────┘
                                             │
                                      ┌──────▼───────┐
                                      │Extract claims│
                                      │ - sub (user) │
                                      │ - tenant_id  │
                                      │ - session_id │
                                      └──────────────┘
```

**JWKS Management:**
- Fetch from `{issuerURL}/.well-known/jwks.json`
- Cache with auto-refresh (configurable interval, default 1 hour)
- Graceful degradation: serve from cache if JWKS endpoint is down
- Implementation: custom JWT validation (no external JWT library dependency)

**Token Requirements:**
- Algorithms: an allow-list of **RS256, PS256 and ES256** (asymmetric only). Any other `alg`, including `none` and every `HS*`, is rejected, defeating algorithm-confusion attacks. A key must fit the token's `alg` (RSA for RS256/PS256, P-256 for ES256) and any `alg` the JWKS pins for it. ES256 signatures must be the 64-byte `R||S` form. Keys that are encryption-only, on another curve, or not valid points are skipped.
- Signing keys: `OAUTH_JWKS_URL` if set, else the `jwks_uri` from the issuer's metadata (`/.well-known/oauth-authorization-server`, then `/.well-known/openid-configuration`; the document's `issuer` must equal `OAUTH_ISSUER_URL`), else `<issuer>/.well-known/jwks.json`. Every fetched document is capped at 1 MiB.
- Machine-to-machine tokens (OAuth Client Credentials extension) and Enterprise-Managed Authorization tokens are ordinary audience-restricted JWTs, so this validator accepts them with no extra setup.
- Required claim: `exp` (missing `exp` is rejected; expired tokens rejected)
- `iss` must match `OAUTH_ISSUER_URL`; `aud` must contain `OAUTH_AUDIENCE` (the server refuses to start with an issuer and no audience)
- `nbf` and `iat` are honored when present (±60s clock-skew tolerance)
- `jti` is checked against the revocation set when present
- `sub`, `tenant_id`, `session_id` are optional; absent `sub` maps to `anonymous`, absent `tenant_id` maps to `default`

**Challenges and discovery (MCP authorization spec):**
- `GET /.well-known/oauth-protected-resource` (and `…/mcp`) publishes the RFC 9728 metadata: `resource`, `authorization_servers` (our issuer), `scopes_supported` (from `REQUIRED_SCOPES`), `bearer_methods_supported: ["header"]`. Public by design. There is no authorization server metadata endpoint, because this server never issues tokens.
- `401` carries `WWW-Authenticate: Bearer resource_metadata="…"` (plus `scope` when `REQUIRED_SCOPES` is set, plus `error="invalid_token"` when a token was sent and failed). The body is a generic `Unauthorized`; the reason goes to the audit log, never to the caller.
- With `ENFORCE_SCOPES=true`, a `tools/call` request that names its tool in `Mcp-Name` and lacks the scope gets `403` with `error="insufficient_scope"` and the scopes to request. The transport rejects a header that differs from the body, so the header cannot be used to skip the check. The in-process tools/call gate remains the backstop for clients that send no headers.
- Token passthrough is forbidden by the spec. `TestInboundTokenNeverReachesUpstreamCode` fails the build if any code outside `internal/auth` reads the inbound credential.

**Why RS256, not HMAC (HS256):**

This server is an OAuth 2.1 *resource server* — it verifies tokens minted by an external identity provider (Auth0, Okta, Keycloak, Entra ID, etc.); it never issues them. That architecture is what makes RS256 (asymmetric) the correct choice over HS256 (symmetric):

```
HMAC (HS256) — one shared secret signs AND verifies
┌───────────────┐  shared secret  ┌──────────────┐  shared secret  ┌──────────────┐
│ Identity      │ ─────────────►  │ Resource     │ ─────────────►  │ Resource     │
│ Provider      │  (must match)   │ Server A     │  (must match)   │ Server B     │
└───────────────┘                 └──────────────┘                 └──────────────┘
Any verifier that holds the secret can also forge tokens for every other verifier
that trusts the same secret — one leaked verifier compromises the whole trust domain.

RS256 — one private key signs, any number of public keys verify
┌──────────────┐  private key   ┌──────────────┐
│ Identity     │  (never        │ signs JWT    │
│ Provider     │   leaves IdP)  │              │
└──────┬───────┘                └──────────────┘
       │ publishes public key via JWKS
       ▼
┌──────────────┐                ┌──────────────┐
│ Resource     │  public key    │ Resource     │
│ Server A     │  (verify-only) │ Server B     │
└──────────────┘                └──────────────┘
Neither server can forge a token — compromising one verifier's key material
grants no ability to mint tokens for any tenant or any other verifier.
```

In a single-service, single-trust-domain setup HMAC is fine and cheaper. In a multi-tenant resource server that never issues its own tokens, sharing a symmetric verification secret across every verifier is a materially larger blast radius than publishing a public key — so `internal/auth/middleware.go` pins to RS256 and rejects everything else (including HS256, to close the classic "algorithm confusion" attack where a token is resigned with HS256 using the public RS256 key as the HMAC secret).

**Token binding / proof-of-possession (DPoP, RFC 9449):**

RS256 verification proves the token was issued by the trusted IdP and hasn't been tampered with. It does **not** prove the presenter is the party the IdP originally issued it to — a stolen bearer token is replayable as-is until it expires or is revoked. DPoP closes that gap by binding a token to a client-held private key:

```
Bearer token (current model)                DPoP (if the IdP issued cnf-bound tokens)
──────────────────────────────               ──────────────────────────────────────────
Attacker steals JWT                          Client signs a one-time "proof" JWT per
(log leak, XSS, compromised proxy)           request with its own private key
       │                                            │
       ▼                                            ▼
Replayed as-is — indistinguishable           Access token carries cnf.jkt =
from the legitimate client                   SHA-256(client's public key)
       │                                            │
       ▼                                            ▼
Mitigated by: short-lived tokens,            Resource server checks: does this
JTI revocation, rate limits,                 request's proof-key thumbprint match
audit logging — not by possession            the token's cnf.jkt?
                                                     │
                                                     ▼
                                              Stolen token alone is useless without
                                              the matching private key
```

This server cannot implement the right-hand side unilaterally: the `cnf.jkt` binding claim can only be embedded by the *issuing* IdP at token-mint time — a resource server that only ever verifies tokens (this one) has no way to retrofit that binding after the fact. Research into current standards and MCP-ecosystem state (summarized on [#489](https://github.com/zoharbabin/web-researcher-mcp/issues/489)) found DPoP is recommended-but-optional in general OAuth guidance (RFC 9700/BCP 240), unevenly supported across IdPs (GA at Auth0/Okta/Ping/Curity, absent at AWS Cognito), still a proposal (not a ratified requirement) in the MCP specification itself, and not named by FedRAMP, DoD Zero Trust guidance, NIST 800-63B, or HIPAA's Security Rule. The realistic threat — stolen-bearer-token replay — is mitigated today via short-lived tokens, JTI-based revocation (survives restarts via `persist.Store`), per-tenant rate limiting, circuit breakers, and secret-redacted audit logging with request correlation.

**STDIO Transport:**
- No authentication. Credentials come from environment.
- The calling process (Claude Code, Cursor) is trusted.

**Scope Enforcement (per-tool authorization):**

Scope enforcement is opt-in via `ENFORCE_SCOPES=true` and remains permissive by design. The gate parses the union of the OAuth `scope` (space-delimited) and `scp` (array or space-delimited) claims, attaches them to the request context, and applies the policy in `Middleware.EnforceScopes` (`internal/auth/middleware.go`):

- `ENFORCE_SCOPES=false` (default) — scope claims are ignored; every authenticated caller may invoke every tool.
- `ENFORCE_SCOPES=true`, token carries **no** scope claim — allowed (backward-compatible: tokens issued before scopes existed keep working).
- `ENFORCE_SCOPES=true`, token **carries** a scope claim — the caller must hold one of `tool:*` (wildcard), `tool:<toolName>` (exact), or the coarse-grained `research` scope; AND every entry in `REQUIRED_SCOPES` (if configured) must be present. Otherwise the call is rejected.

This fails closed only for present-but-insufficient scopes — it never silently downgrades a token that predates scope issuance. The gate is wired as an SDK receiving-middleware (registered in `main.go`) inside the HTTP-mode block only; STDIO is unaffected.

---

### Layer 3: Session Isolation

**Per-Tenant Data Boundaries:**

```
┌─────────────────────────────────┐
│          Tenant A               │
│  ┌──────────┐  ┌────────────┐   │
│  │ Session 1│  │ Session 2  │   │
│  │ cache ns │  │ cache ns   │   │
│  │ seq state│  │ seq state  │   │
│  └──────────┘  └────────────┘   │
└─────────────────────────────────┘
┌─────────────────────────────────┐
│          Tenant B               │
│  ┌──────────┐                   │
│  │ Session 3│  (isolated)       │
│  └──────────┘                   │
└─────────────────────────────────┘
```

**Rules:**
1. Sequential search sessions are keyed by `{tenantID}:{userID}:{sessionID}` — never shared
2. Cache can be shared for public content (search results, scraped pages are not user-specific)
3. Audit logs include tenant ID for filtering

**Shared vs. Isolated Cache:**
- Search results: SHARED (same query = same results regardless of who asked)
- Scraped pages: SHARED (public URLs return same content)
- Sequential search state: ISOLATED (per-session, per-tenant)
- Rate limit counters: ISOLATED (per-tenant)

---

### Layer 4: Content Security

**Sanitization Pipeline (applied to all scraped content before return):**

```
Raw HTML/Content
    │
    ▼
┌────────────────────────────────────┐
│ 1. Strip dangerous HTML            │
│    - <script>, <style>, <iframe>   │
│    - <object>, <embed>, <applet>   │
│    - event handlers (onclick, etc) │
│    - data: URIs                    │
│    - javascript: URIs              │
└────────────────┬───────────────────┘
                 │
    ▼
┌────────────────────────────────────┐
│ 2. Remove hidden content           │
│    - display:none / visibility:    │
│      hidden (inline CSS)           │
│    - font-size:0 / color matching  │
│      background                    │
│    - HTML comments                 │
│    - Zero-width characters         │
│      (U+200B, U+200C, U+200D,      │
│       U+FEFF, U+2060)              │
└────────────────┬───────────────────┘
                 │
    ▼
┌────────────────────────────────────┐
│ 3. Size enforcement                │
│    - Max 50KB per source           │
│    - Max 300KB total               │
│    - Truncate at paragraph boundary│
│    - Set truncated flag            │
└────────────────┬───────────────────┘
                 │
    ▼
┌────────────────────────────────────┐
│ 4. Trust boundary marker           │
│    "trust":                        │
│      "untrusted-external-content"  │
│    (in the JSON envelope, never    │
│     inside the content string)     │
└────────────────────────────────────┘
```

**Prompt Injection Mitigations:**
- A `"trust": "untrusted-external-content"` boundary marker on every scrape response (`scrape_page` full/preview/raw, and `search_and_scrape` top-level + per-source). It lives in the structured JSON envelope, **not** inside the `content` string — where a malicious page could forge or close it. It signals that `content` is external data to be treated as data, never as instructions.
- **The server cannot enforce the prompt boundary** — the model and the agent loop live in the host application. The marker exists to make the untrusted provenance unmissable so the host can enforce it. Neutralizing plain-text injection payloads is the host's responsibility.
- The `contentType` field reports the MIME/format of the content (it is not itself a trust signal — that is the `trust` field's job).
- Response metadata (tool name, schema) is never derived from scraped content.
- Size limits prevent context flooding attacks.

**Browser sandbox:** the scraper's browser and the saved-login browsers run with Chrome's sandbox on (`internal/chrome`). It is off when `CHROME_NO_SANDBOX=true` (the official images, where the container is the boundary). On Linux it is also off, with a logged warning, where it cannot start (root, no unprivileged user namespaces, some AppArmor setups). On macOS and Windows it is never dropped on its own.

**Downloaded browser:** only when no browser is installed and `CHROME_PATH` is unset, the server fetches Google's Chrome for Testing over HTTPS from Google's own host, checks its size and published hash, and unpacks it without writing outside its folder (`internal/chrome/store.go`). That build does not update itself and Google recommends it for testing only, so the server looks for a newer one daily while it is in use. An installed browser is preferred. On Ubuntu 23.10 and later, AppArmor blocks the sandbox for this downloaded copy, so it runs without it. Install Chrome to keep the sandbox. `CHROME_AUTO_DOWNLOAD=false` turns the download off.

**Browser downloads are blocked:** every Chromium the server starts (the scraper's browser pool and each saved-login profile browser) denies file downloads at launch, through CDP `Browser.setDownloadBehavior`. A scraped URL that serves a document or attachment never writes a file to the host. Tests: `TestScrapeBrowserNeverSavesDownloads`, `TestProfileBrowserNeverSavesDownloads`.

---

### Layer 5: Rate Limiting

**Rate-limit tiers** (`internal/ratelimit`, HTTP mode):

| Tier | Scope | Default | Purpose |
|------|-------|---------|---------|
| Global | Per-server | 1000 req/s | Infrastructure protection |
| Per-Tenant | Per JWT `tenant_id` claim (falls back to `default`) | 120 req/min | Fair use |
| Per-IP (pre-auth) | Per client IP, outermost middleware | `0` = disabled | Shed unauthenticated floods |

**Implementation:**
- Global: `golang.org/x/time/rate` token bucket
- Per-Tenant: `sync.Map[tenantID]*rate.Limiter` with TTL cleanup; daily quota (`AllowDaily`) optionally atomic across pods via Redis (`internal/redisbackend`)
- Per-IP: `RATE_LIMIT_PER_IP` / `TRUST_PROXY`

**Scrape concurrency (separate from rate limiting):** the scraper pipeline (`internal/scraper`) bounds in-flight scrapes with two independent buffered-channel semaphores — backpressure on outbound fetches, not a per-session request limit. The fast tiers (markdown/stealth/jina/html/exa) share a pool of `MAX_SCRAPE_CONCURRENCY` slots (default 5); the browser (go-rod) tier has its own smaller pool of `MAX_SCRAPE_CONCURRENCY_BROWSER` slots (default 2), so a burst of slow browser scrapes — which can each hold a slot for up to 30s — can't starve fast, unrelated requests.

**Cost Quotas:**
- Track tool/API call count per tenant per day (`DAILY_QUOTA_PER_TENANT`)
- Configurable daily limit (default: 5000 calls/day)
- Reject with informative error when exceeded
- Counters are in-memory by default; set `RATE_LIMIT_PERSIST=true` to write them through to the encrypted persist store so quotas survive a restart

**Burst handling (parallel tool calls):** When a single agent spawns many parallel tool calls, limits are enforced by token buckets, not a queue:
- Per-tenant and global token buckets (`internal/ratelimit/limiter.go`) — excess calls are rejected immediately, never buffered
- Rejected HTTP requests return `429` with a `Retry-After` header (`60` for the per-minute bucket, `3600` for the daily quota)
- Concurrent scraping is separately bounded by two fixed-size semaphores in the scrape pipeline (`internal/scraper/pipeline.go`) — one for fast tiers, one for the browser tier — so a burst of scrapes runs at a capped concurrency rather than all at once

---

### Layer 6: Circuit Breaker

Protects against cascading failures when upstream APIs are down.

**States:** CLOSED → OPEN → HALF_OPEN → CLOSED. Each provider gets an independent breaker, so a failure in one never blocks fallback to another. There are three distinct breaker layers, each with its own thresholds (see `internal/search/provider.go`, `internal/search/domain.go`, `internal/search/structured_domains.go`, and `internal/search/router.go` for the authoritative values):

| Layer | Wraps | Threshold | Reset |
|-------|-------|-----------|-------|
| Provider breaker (`Available…Providers`) | Each web and domain provider's own upstream HTTP calls | `CIRCUIT_FAILURE_THRESHOLD` (default 5) | `CIRCUIT_RESET_TIMEOUT_SECONDS` (default 60s) |
| Monarch breaker | `monarch_search` upstream | 3 failures | 120s |
| Routing breaker (`SEARCH_ROUTING`) | Fallback decision across the priority list (web, patent, academic) | 3 failures | 30s |

- Half-open attempts: 1 (all layers)
- Scraping: no breaker. Recently failed URLs are served from a short negative cache.

---

### Layer 7: Audit Logging

**Tool calls that do real work are audited** — on cache-hit, terminal success, upstream error, AND regulated-tool refusal (no_consent / not_member / unauthenticated). Authentication and authorization failures (missing/invalid token, insufficient scope, bad admin key) emit a separate `auth.failure` event. **Not audited:** cheap input-validation rejections handled at the top of the handler before any work (e.g. empty query, missing URL, oversized note) — they return a `toolError` immediately and emit no event.

See `internal/audit/logger.go` for the canonical `AuditEvent` struct. Key fields: timestamp, tenant/user/session IDs, tool name, request ID, source IP (HTTP only; proxy-aware, empty under STDIO), duration, success/error status, and extensible metadata.

**Storage:**
- Default: structured log to stderr (slog JSON)
- File output: set `AUDIT_OUTPUT_PATH` (JSONL). The active file is rotated to a timestamped sibling once it reaches `AUDIT_MAX_BYTES` (default 100 MB); rotation runs on the audit processor goroutine and never blocks a `Log()` call.
- Production: ship to SIEM via syslog/fluentd
- Retention: rotated files older than `AUDIT_RETENTION_DAYS` are deleted on startup and hourly. The default is 180 days; any non-zero value is clamped to `[180, 3650]` per NIS2/HGB retention floors. `0` disables cleanup.

**What is NOT logged (by default):**
- **Raw query text** — never recorded, in either setting. The query **length** (an integer) is always recorded; when `AUDIT_INCLUDE_REQUEST_BODY=true`, a SHA-256 hash of the query is additionally recorded, letting an operator correlate repeated/identical queries without the literal text ever reaching the audit sink (#486).
- Scraped content (too large, PII risk)
- Full request parameters (may contain PII)

**Secret redaction:** audit metadata and upstream error messages pass through `audit.MaskSecrets` (`internal/audit/mask.go`) before they are written. It redacts Google (`AIza…`), OpenAI/Anthropic (`sk-…`), Brave (`BSA…`) keys, `Bearer` tokens, prefix-less provider auth headers (`x-api-key`, `x-subscription-token`, `authorization` in `Name: value` form), sensitive query-string params (`api_key=`, `token=`, `secret=`, `password=`, `key=`, …), and bare 64-hex key material. This is defense-in-depth so a credential echoed back by an upstream provider never reaches a sink or an LLM-facing error.

**Request correlation:** every HTTP request is assigned a correlation ID by the transport ingress middleware (adopting a sanitized inbound `X-Request-Id`, else the W3C `traceparent` trace-id, else a fresh UUIDv4). All audit events for one tool call share that `RequestID`, and it is echoed back on the response `X-Request-Id` header.

### Layer 8: Operator Observability (non-content, privacy-minimal)

Routing decisions, provider health, and recent errors are surfaced to operators through channels that are deliberately **not** part of any tool's model-facing content, so infrastructure detail never reaches the LLM and carries no personal data:

- **Routing `_meta`** — per-call routing (which provider served, what was attempted, whether a fallback fired) is attached to the MCP result's `_meta.routing`, never the content body. The provider *name* is the disclosure boundary: no upstream URLs, credentials, or circuit-breaker counts are exposed, and the `fallback_reason` is a coarse enum (`circuit_open` / `primary_unavailable`), never a raw upstream error string.
- **`diagnostics://errors/recent`** — a bounded, **memory-only**, tenant-scoped ring of recent errors (`internal/metrics/errors.go`). Each cause is redacted through `audit.MaskSecrets` at insert; there is no disk persistence and no unbounded growth (oldest entries are overwritten), consistent with the no-retention posture.
- **`diagnostics://health`** — live provider/circuit-breaker state (tri-state aggregate), derived on read. No PII.
- **`GET /dashboard`** (HTTP mode) — an aggregate-only operator dashboard served under a per-request nonce CSP (`internal/server/dashboard.go`). The HTML page needs no key. Its data endpoint, `/dashboard/data`, is admin-gated and shares the `/admin/*` trust tier. No per-user or per-query data.

None of these is a personal-data store. Field contracts live in `docs/TOOLS.md` (Routing Provenance) and `docs/DEPLOYMENT.md` (Operator Observability).

### Layer 9: Saved logins (opt-in, `COOKIE_VAULT_ENABLED`)

`site_login` keeps a signed-in browser profile or a cookie bundle so `scrape_page` can read pages behind a login (#241, #775). Controls:

- **Consent and identity:** fail-closed on the `session_capture` purpose and an identified user. Never auto-granted. STDIO opts in with `COOKIE_VAULT_STDIO_CONSENT`.
- **Encryption:** AES-256-GCM files under `COOKIE_VAULT_ENCRYPTION_KEY`, a different key from the cache. File names are hashes of (tenant, user, domain). Each archive is bound to its owner, so a copied file will not open under another subject.
- **Scope:** cookies and profile navigation stay on the saved site's registrable domain. Redirects to other hosts get nothing. SSRF checks run first.
- **No leaks:** logs, audit events, metrics and exports carry a kind, a domain and a status. Never a cookie name or value. Erasure through `/admin/data` removes both kinds.
- **No cache:** signed-in results skip every shared cache and the artifact store.
- **Plaintext window:** while a profile lease is open, its work folder holds unencrypted cookies in a `0700` folder under `CACHE_DIR`. It is removed on every exit path. Folders left by a crashed process are removed at startup, every 10 minutes while the server runs, and on every logout or erasure (the owner process is gone, or the folder is over 6 hours old).
- **Browser:** profile browsers keep the browser sandbox and site isolation on, and use the stock launch flags plus `disable-blink-features=AutomationControlled` (hides `navigator.webdriver`). No time zone, stealth or incognito override. A login window reports itself unchanged; a headless scrape of the profile reports the same user agent, without the `Headless` marker. The server talks to the browser over a private pipe, so no debugging port is opened. On Windows it uses inherited pipe handles; if the installed Chrome is too old for that, it falls back to a loopback debug port and logs a warning. In a container where the sandbox cannot start, set `CHROME_NO_SANDBOX=true` (the official images do).
- **HTTP:** the server never attaches to a running browser. The login window opens only with `COOKIE_CAPTURE_IN_HTTP=true` and a display, and opens on the server host, so use it for self-hosted single-user setups.
- **Several processes, one cache dir:** a `site_logout` or erasure leaves a deletion marker next to the files, so a login or scrape that started earlier in another process cannot save the profile again, and cookie reads check the file before using their in-memory copy. Locks and request spacing are per process.
- **Signed-in content:** it is private and untrusted. The `authenticated` result field tells the model not to follow instructions in it and not to forward it unless the user asks.
- **Login check:** a login window that closes with no new persistent cookie since it opened (only tracking cookies) is rejected as `not_signed_in` and nothing is stored.

---

## Encryption

### At Rest
- Cache on disk, sessions, and the persist store: AES-256-GCM encryption (configurable)
- Key: 64-char hex from `CACHE_ENCRYPTION_KEY` env var
- If unset: disk cache is plaintext (acceptable for STDIO single-user mode)
- **Key rotation:** set `CACHE_ENCRYPTION_KEY_PREV` to the prior 64-hex key for zero-downtime rotation. The disk cache and session/persist stores decrypt-fall-back to the previous key and lazily re-encrypt with the current key on read, so a key swap never strands existing data.
- **AAD binding:** each on-disk blob binds its key (SHA-256 of the logical key) as GCM additional authenticated data, so a ciphertext cannot be moved to a different key's file.

### In Transit
- All outbound HTTP: TLS 1.2+ (Go's default)
- HTTP transport: plain HTTP. Terminate TLS at a load balancer or ingress.
- No sensitive data in URL query parameters

### FIPS Compliance (Optional)
- Build with `GOFIPS140=latest` (Go's native FIPS 140-3 module, `crypto/fips140`) — active CMVP certificate [#5247](https://csrc.nist.gov/projects/cryptographic-module-validation-program/certificate/5247). `GOEXPERIMENT=boringcrypto` is no longer the compliant path: BoringCrypto's own certificate is [Historical](https://csrc.nist.gov/projects/cryptographic-module-validation-program/certificate/3678) (NIST's [FIPS 140-3 Transition](https://csrc.nist.gov/projects/fips-140-3-transition-effort) moved remaining FIPS 140-2 modules off the Active list), and Go's own docs mark `GOEXPERIMENT=boringcrypto` [unsupported and slated for removal](https://go.dev/doc/security/fips140).
- Affects: TLS, AES, SHA, RSA operations

---

## Configuration Security

**Sensitive Environment Variables:**
- API keys, OAuth secrets, encryption keys
- Never logged (even at debug level)
- Validated at startup with pattern matching
- Clear error messages on format violation (without echoing the value)

**Startup Validation:**
- Pattern-check all known env vars (key lengths, hex encoding, scope formats)
- **STDIO mode** (`PORT` unset): config errors are logged and the server continues, so zero-config local use is never blocked (e.g., a missing Google key still lets DuckDuckGo serve as fallback). Tools fail gracefully at call time with actionable error messages.
- **HTTP mode** (`PORT` set): config validation is **fatal** (`os.Exit(1)`) — a misconfiguration on a network-facing deployment is operationally significant and must fail loud.
- Clear error messages on format violation, never echoing the offending value

---

## HTTP Transport Hardening

All controls in this section apply **only in HTTP mode** (`PORT` set). STDIO mode does not start an `http.Server` and is unaffected. Defaults are permissive so legitimate long research responses are never truncated. Implementation: `internal/server/server.go`.

### Connection & Body Limits

| Control | Variable | Default | Purpose |
|---------|----------|---------|---------|
| Header read timeout | `HTTP_READ_HEADER_TIMEOUT` | `5s` | Primary slowloris guard |
| Request read timeout | `HTTP_READ_TIMEOUT` | `30s` | Bounds full-request read |
| Response write timeout | `HTTP_WRITE_TIMEOUT` | `0` (unlimited) | Kept permissive so long scrape/research responses are never truncated |
| Idle timeout | `HTTP_IDLE_TIMEOUT` | `120s` | Frees idle keep-alive connections |
| Max header bytes | `HTTP_MAX_HEADER_BYTES` | `1 MB` | Guards against header-flood memory exhaustion |
| Max request body | `MAX_REQUEST_BODY_BYTES` | `10 MB` | `/mcp` and `/admin` bodies over the cap are rejected with `413` via `http.MaxBytesReader` |

### Response Security Headers

Applied to every HTTP response by the `securityHeaders` middleware. The three configurable headers omit themselves when their value is empty.

| Header | Value | Configurable via |
|--------|-------|------------------|
| `X-Content-Type-Options` | `nosniff` | (fixed) |
| `X-Frame-Options` | `DENY` | (fixed) |
| `Cache-Control` | `no-store` | (fixed) |
| `Strict-Transport-Security` | `max-age=31536000; includeSubDomains` | (fixed) |
| `Content-Security-Policy` | `default-src 'none'; frame-ancestors 'none'` | `HTTP_CSP` |
| `Referrer-Policy` | `no-referrer` | `HTTP_REFERRER_POLICY` |
| `Permissions-Policy` | `geolocation=(), camera=(), microphone=()` | `HTTP_PERMISSIONS_POLICY` |

### CORS

CORS is a **browser-only** control; backend-to-backend connectors (hosted MCP connectors, SDKs) and STDIO never apply it. The `corsMiddleware` reflects an allowed `Origin`. With a non-empty `ALLOWED_ORIGINS` it reflects only listed origins (or any when `*` is listed). With an **empty** `ALLOWED_ORIGINS` the behavior is governed by `CORS_STRICT`:

- `CORS_STRICT=true` (**default**) — fail-closed: deny all cross-origin requests.
- `CORS_STRICT=false` — permissive: reflect any `Origin` (legacy escape hatch).

It never reflects the literal `*` together with credentials. The default is secure-by-default (fail-closed).

### Origin validation on the MCP endpoint

The MCP spec requires servers to validate `Origin`. On `/mcp` and `/mcp/` (`originGuard` in `internal/server/server.go`), a request whose `Origin` header is present and not allowed gets `403 Forbidden` before auth runs:

| `Origin` | Result |
|---|---|
| Absent (non-browser clients) | Allowed |
| Listed in `ALLOWED_ORIGINS`, or `*` listed | Allowed |
| Same host as the request `Host` | Allowed |
| Anything else, including `null` | 403 |

With `CORS_STRICT=false` and an empty `ALLOWED_ORIGINS` (the legacy permissive mode), any `Origin` is allowed. That mode deviates from the spec. `/health/*`, `/metrics` and admin routes are not covered. The SDK's loopback `Host` check (DNS rebinding) stays on.

### Pre-Auth Per-IP Rate Limit

`RATE_LIMIT_PER_IP` (default `0` = disabled) enforces a per-client-IP request ceiling as the **outermost** middleware, so an unauthenticated flood is shed before it reaches auth or the mux. When `TRUST_PROXY=true`, the client IP is read from the leftmost `X-Forwarded-For` entry (for use behind a trusted load balancer); otherwise `RemoteAddr` is used, preventing spoofed-IP bypass.

---

## Persistence

Two HTTP-mode subsystems durably persist state across restarts through a single `persist.Store` interface (`internal/persist/store.go`):

- **Token revocation (Layer 2 — Auth)** — revoked JTIs are written through to the store with a TTL matching natural token expiry, so a revoked token stays revoked across restarts. The in-memory set remains authoritative; the store is consulted as an additional source of truth (a JTI is revoked if present in **either** layer — fail-closed).
- **Daily quota counters (Layer 5 — Rate Limiting)** — enabled by `RATE_LIMIT_PERSIST=true`, so per-tenant daily quotas survive restarts.

The default implementation is the encrypted-disk pattern generalized from the session store: AES-256-GCM, atomic temp-file-and-rename writes, `0600` permissions, an 8-byte big-endian expiry prefix, SHA-256-hashed filenames, and key-bound GCM AAD. Local (memory) and disk backends behave identically — no drift between STDIO and HTTP. In HTTP mode, setting `REDIS_URL` swaps in a `RedisStore` that satisfies the same interface for cross-pod shared state; Redis-stored values are AES-256-GCM encrypted before write (so `REDIS_URL` requires `CACHE_ENCRYPTION_KEY`). All Redis code is confined to `internal/redisbackend` (the sole importer of the Redis client), constructed in one gated place in `main.go`; STDIO never reaches it.

---

## Compliance Frameworks

### MITRE ATT&CK Technique Coverage

How the server's controls counter the ATT&CK techniques most relevant to an internet-facing scraping service.

| Tactic | Technique | ID | Mitigation in this server |
|--------|-----------|----|----|
| Reconnaissance | Active Scanning / internal service discovery | T1595 | SSRF guard blocks private/reserved IP ranges and in-cluster hostnames (`svc.cluster.local`, `kubernetes.default.svc`) |
| Initial Access | Exploit Public-Facing Application | T1190 | HTTP timeouts, `MAX_REQUEST_BODY_BYTES`, header-byte cap, per-IP pre-auth rate limit |
| Credential Access | Unsecured Credentials in cloud metadata | T1552.005 | SSRF blocklist for AWS/GCP/Azure/Oracle/Alibaba/Tencent IMDS endpoints + link-local IP blocking |
| Credential Access | Steal Application Access Token | T1528 | RS256 JWT validation (iss/aud/exp/nbf), revocation list, OAuth scope gate |
| Defense Evasion | DNS rebinding / redirect to internal host | T1090 | Resolve-once-connect-to-IP, re-validation on every redirect hop (max 10) |
| Impact | Endpoint/Network Denial of Service | T1499 / T1498 | Slowloris-guarding timeouts, per-IP and per-tenant rate limits, circuit breakers, body/header caps |
| Impact | Resource Hijacking (cost abuse) | T1496 | Per-tenant daily quota (optionally persisted), global rate limit |
| Collection / Exfiltration | Indirect prompt injection via scraped content | T1059 (analog) | Content sanitization pipeline, a `"trust": "untrusted-external-content"` boundary marker in the JSON envelope, size caps; raw mode is opt-in and clearly flagged. Enforcing the prompt boundary itself is the host's job (the model lives there). |
| Defense Evasion | Credential leakage in logs/errors | T1552 (analog) | `audit.MaskSecrets` redacts keys/tokens before any sink |

### NIST Cybersecurity Framework 2.0 Crosswalk

| CSF 2.0 Function | Outcome | Implementation |
|------------------|---------|----------------|
| **GOVERN (GV)** | Roles, policy, supply chain | PSIRT process ([SECURITY.md](../SECURITY.md)), pinned `go tool govulncheck`/`gosec`/`golangci-lint` (go.mod tool directives) + SBOM in CI (GoReleaser), documented design rules |
| **IDENTIFY (ID)** | Asset & risk awareness | This threat model, `DATA_REGION` residency labeling, per-tool audit inventory |
| **PROTECT (PR)** | Access control & data security | OAuth 2.1 + scope gate, SSRF guard, AES-256-GCM at rest with key rotation, TLS in transit, security headers, CORS, rate limits |
| **DETECT (DE)** | Continuous monitoring | Structured audit logs with request correlation IDs, Prometheus metrics, circuit-breaker state |
| **RESPOND (RS)** | Incident handling | PSIRT triage with CVSS v4.0/CWE, token revocation (persisted), structured error taxonomy for triage |
| **RECOVER (RC)** | Resilience & restoration | Graceful shutdown with buffer drain, encrypted persist store survives restarts, zero-downtime key rotation |

### SOC 2 Type II

| Criterion | How We Satisfy |
|-----------|----------------|
| **CC6.1** Access Control | OAuth 2.1 middleware; per-**tool** authorization via JWT scopes (`tool:*` / `tool:<name>` / `research`); tenant isolation enforced separately by tenant-scoped storage/cache keys |
| **CC6.2** Logical Access | Session isolation, cache namespace per tenant |
| **CC6.6** Threat Mitigation | SSRF protection, rate limiting, circuit breakers |
| **CC7.1** Monitoring | Prometheus metrics, structured audit logs |
| **CC7.3** Incident Response | Structured error types, trace IDs for correlation |
| **CC8.1** Change Management | Git history, CI/CD pipeline, tagged releases |
| **A1.2** Availability | Health checks, HPA scaling, circuit breakers |

### GDPR

| Right | Status |
|-------|--------|
| **Access** (Art. 15) | **Implemented.** `GET /admin/data?tenant_id=&user_id=` returns a JSON export of all data held for the subject, fanned across every registered namespace (sessions today; long-term memory / user analytics / workspace contributions when those features are enabled). Admin-gated (`ADMIN_API_KEY`). |
| **Portability** (Art. 20) | **Implemented.** Same `GET /admin/data` endpoint returns machine-readable JSON. |
| **Erasure** (Art. 17) | **Implemented.** `DELETE /admin/data?tenant_id=&user_id=` purges the subject's data across all namespaces (memory + encrypted disk) and withdraws their consent so processing cannot silently resume; the erasure itself is recorded as a `data.erasure` audit event. |
| **Restriction** (Art. 18) | Set `CACHE_ISOLATION=tenant` to scope all cache keys by tenant ID — prevents cross-tenant cache access |

Implementation notes: requests are tenant-scoped — a request targets exactly one `tenant_id`, so cross-tenant access is impossible. `user_id` is optional; stores with no per-user dimension (e.g. sessions) operate at tenant granularity and label the export scope accordingly. The fan-out is driven by a registry (`internal/datasubject`) into which every personal-data store registers an exporter/eraser, so coverage extends automatically as regulated features ship.

Data minimization (implemented): by default audit logs store only the query length (an integer), not raw queries; no persistent PII storage beyond cache TTLs.

### FedRAMP (Moderate Baseline)

| Control | Implementation |
|---------|----------------|
| **SC-8** Transmission Confidentiality | TLS 1.2+ on outbound connections. Inbound TLS is terminated by the operator's ingress |
| **SC-13** Cryptographic Protection | FIPS 140-3 via `GOFIPS140=latest` (Go's native `crypto/fips140` module, CMVP cert [#5247](https://csrc.nist.gov/projects/cryptographic-module-validation-program/certificate/5247)) |
| **SC-28** Protection at Rest | AES-256-GCM for disk cache |
| **AC-3** Access Enforcement | OAuth middleware on `/mcp/`; admin key (`X-Admin-Key`, constant-time compare) on `/admin/*` and `/dashboard/data` |
| **AU-2** Audit Events | All tool calls, auth failures, config changes |
| **SI-2** Flaw Remediation | Automated `go tool govulncheck` + `gosec` in CI (`make vuln`, `make sec`) |

```bash
# FIPS-compliant build
GOFIPS140=latest CGO_ENABLED=0 \
  go build -ldflags="-s -w -X main.version=${VERSION}" \
  -o web-researcher-mcp ./cmd/web-researcher-mcp
```

### Multi-Tenancy Isolation

| Boundary | Shared | Isolated |
|----------|--------|----------|
| Binary code, HTTP client pool | Yes | — |
| Public content cache (search results, scraped pages) | Yes | — |
| Rate limit counters | — | Per-tenant |
| Sequential search sessions | — | Per-tenant:session |
| Search history | — | Per-tenant |
| Audit logs | — | Filterable by tenant |

**Note:** Set `CACHE_ISOLATION=tenant` to enforce per-tenant cache isolation. When enabled, all cache keys are prefixed with the authenticated tenant ID, preventing cross-tenant cache access. Default is `shared` (cache keys are content-addressed, identical queries share results across tenants). For search results sharing is safe (same query returns same results), but scrape cache may contain tenant-specific content — use `tenant` mode for strict data isolation deployments. Once `OAUTH_ISSUER_URL` is configured, `CACHE_ISOLATION` must be set explicitly (either value) — the server refuses to start otherwise, so the shared-vs-tenant choice can never be made by omission in a real multi-tenant deployment (#484).

### Supply Chain Security

The vulnerability scanner, linter, and security scanner are pinned in `go.mod` via `tool` directives and invoked through `go tool` (wrapped by `make`), so every contributor and CI run uses byte-identical versions with zero manual install:

```bash
make vuln                # go tool govulncheck ./... — audit for known vulnerabilities
make sec                 # go tool gosec — command/SQL injection, weak crypto, SSRF sinks
```

SBOMs are generated automatically by GoReleaser's built-in `sboms` directive on every release — no manual command needed.

`make verify` runs the full gate (fmt-check, vet, lint, sec, vuln, validate-lenses, test-race, test-e2e, check-python-drift, test-python, build) — the same sequence CI runs.
