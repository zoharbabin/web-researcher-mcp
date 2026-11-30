# MCP Compliance

Where this server stands against MCP spec **2026-07-28**, with the test that proves each row. Older protocol versions still work: the server negotiates down to 2024-11-05.

Spec pages: [base protocol](https://modelcontextprotocol.io/specification/2026-07-28/basic) · [Streamable HTTP](https://modelcontextprotocol.io/specification/2026-07-28/basic/transports/streamable-http) · [authorization](https://modelcontextprotocol.io/specification/2026-07-28/basic/authorization) · [changelog](https://modelcontextprotocol.io/specification/2026-07-28/changelog).

Status: **Pass** (tested), **Not adopted** (on purpose, reason below), **Blocked** (waiting on the Go SDK).

## Independent check

`make test-conformance` runs the official suite (`@modelcontextprotocol/conformance`, version pinned in `scripts/conformance.sh`) against the real binary. It fails on any failure that is not listed in `conformance-baseline.yml`, on any stale entry there, and on any failure in a listed scenario that is not a missing test fixture (`scripts/conformance_check.py`). The baseline holds only scenarios that need fixture tools this server does not have, plus the Tasks extension (not implemented, see below).

## Base protocol and transport

| Requirement | Status | Tests |
|---|---|---|
| `server/discover` lists supported versions, capabilities, `resultType`, `ttlMs`, `cacheScope` | Pass | `TestProtocol2026_Discover` |
| Every request carries `_meta`; a missing one is `-32602` / 400 | Pass | `TestProtocol2026_MissingMeta` |
| Unknown version: `-32022` / 400 with `data.supported` | Pass | `TestProtocol2026_UnsupportedVersion` |
| `Mcp-Method` and `Mcp-Name` must match the body: `-32020` / 400 | Pass | `TestProtocol2026_HeaderMismatch` |
| Unknown tool `-32602`; unknown method and removed `ping` `-32601` / 404 | Pass | `TestProtocol2026_UnknownTool`, `TestProtocol2026_UnknownAndRemovedMethods` |
| Resource not found is `-32602` with `data.uri`, never `-32002` | Pass | `TestProtocol2026_ResourceNotFound`, `TestMissingResourceIsInvalidParamsWithURI`, `TestArtifact_MissReturnsError` |
| No protocol sessions: `Mcp-Session-Id` ignored and never sent | Pass | `TestProtocol2026_SessionIDIsIgnored` |
| GET and DELETE on the endpoint return 405; notifications return 202 | Pass | `TestProtocol2026_GetAndDeleteAreNotAllowed`, `TestProtocol2026_NotificationIsAccepted` |
| One endpoint path that answers POST without a redirect | Pass | `TestMCPEndpointAnswersWithoutRedirect`, `TestHTTP_MCPPathWithoutSlash` |
| Invalid `Origin` gets 403; no `Origin` is allowed | Pass | `TestMCPEndpointOriginValidation`, `TestMCPEndpointAllowsSameOrigin`, `TestHTTP_MCPOriginValidation` |
| DNS rebinding protection on loopback | Pass | `TestMCPEndpointRejectsReboundHost` |
| `X-Accel-Buffering: no` on SSE responses | Pass | `TestMCPEndpointDisablesProxyBuffering`, `TestMCPEndpointDisablesProxyBufferingOnErrors`, `TestHTTP_BindAddrAndNoProxyBuffering` |
| Local servers can bind to localhost only (`BIND_ADDR`) | Pass | `TestListenAddr`, `TestLoadBindAddr` |
| Older clients (`initialize`, 2025-11-25 and earlier) still work | Pass | `TestProtocol2026_LegacyInitializeStillWorks` |
| STDIO speaks the same stateless protocol | Pass | `TestProtocol2026_STDIO_NoInitialize` |
| Tool errors are results with `isError`, not HTTP errors | Pass | `TestProtocol2026_ToolCallValidationErrorIsToolError` |

## Lists, caching and capabilities

| Requirement | Status | Tests |
|---|---|---|
| `tools/list` in a deterministic order | Pass | `TestProtocol2026_ToolsListIsSortedAndCacheable` |
| `ttlMs` and `cacheScope` on discover, lists and reads; one scope per list | Pass | `TestListResultsCarryStaticPublicHints`, `TestResourceReadHintsFollowTheURI`, `TestReadResourceHints` |
| Declare only what we serve: no `logging`, no `listChanged` | Pass | `TestDiscoverAdvertisesOnlyWhatWeServe` |
| Every tool has annotations and a valid output schema | Pass | `TestAllToolsHaveAnnotations`, `TestOutputSchemaMatchesResponse` |
| `tools/list` payload stays within a size budget | Pass | `TestToolsListSizeBudget` |

## Authorization (when `OAUTH_ISSUER_URL` is set)

| Requirement | Status | Tests |
|---|---|---|
| Protected resource metadata (RFC 9728), public | Pass | `TestMetadataHandlerDocument`, `TestMetadataPaths`, `TestProtectedResourceMetadataIsPublic`, `TestOAuth_ProtectedResourceMetadata` |
| 401 carries `WWW-Authenticate` with `resource_metadata`, `scope`, `error` | Pass | `TestChallengeFormat`, `TestResourceMetadataURL`, `TestMissingCredentialsChallenge`, `TestUnauthorizedMCPRequestCarriesChallenge`, `TestOAuth_ChallengeOn401` |
| 401 body leaks no validation detail | Pass | `TestOAuth_InvalidTokenChallengeLeaksNothing` |
| 403 `insufficient_scope` with the scopes to request | Pass | `TestInsufficientScopeIs403WithChallenge`, `TestInsufficientScopeListsMissingRequiredScopes`, `TestOAuth_InsufficientScopeIs403OverHTTP` |
| Audience is validated; startup fails without `OAUTH_AUDIENCE` | Pass | `TestLoadOAuthAudienceRequiredWithIssuer`, `TestOAuth_AudienceRequiredAtStartup` |
| No token passthrough to upstream services | Pass | `TestInboundTokenNeverReachesUpstreamCode` |
| We publish no authorization server metadata (we are not one) | Pass | `TestNoFakeAuthorizationServerMetadata` |
| Signing keys found via issuer metadata; RS256, PS256, ES256; no algorithm confusion | Pass | `TestJWKSDiscovery`, `TestAlgorithmsAccepted`, `TestUnsafeAlgorithmsRejected`, `TestAlgorithmKeyConfusionRejected`, `TestOAuth_DiscoveredJWKSAndES256` |

## Extensions and newer features

| Feature | Status | Notes and tests |
|---|---|---|
| Progress notifications | Pass | `search_and_scrape`, `research_panel`. `TestSearchAndScrapeProgress`, `TestResearchPanelProgress`, `TestHTTP_ProgressNotificationsOnTheRequestStream` |
| Cancellation frees resources | Pass | `TestCancelledScrapeReleasesTheSlot` |
| Multi round-trip requests (elicitation) | Pass | One opt-in use: cost confirmation in `research_panel`. `TestPanelConfirm_AcceptedRunsTheModels`, `TestConfirmPanelCost_RetryValidation`, `TestHTTP_PanelCostConfirmationRoundTrip` |
| Server Card extension (Beta) | Pass | `GET /mcp/server-card`. `TestServerCardContent`, `TestServerCardAgreesWithDiscover`, `TestHTTP_ServerCardIsPublicAndConsistent` |
| Python client speaks 2026-07-28 with legacy fallback | Pass | `tests/python/test_client.py` (`TestStatelessMode`, `TestLegacyFallback`) |
| Conformance suite in CI | Pass | `scripts/conformance.sh`, job `📜 MCP Conformance` |
| Tasks extension (Beta) | Blocked | The Go SDK has no Tasks support yet (issue #934) |
| DPoP, workload identity | Not in the spec | Still drafts (issue #489) |

## Not adopted, on purpose

| Feature | Why |
|---|---|
| Roots, Sampling, Logging | Deprecated in 2026-07-28 (12-month window). New code should not use them. |
| HTTP+SSE transport | Deprecated. We serve Streamable HTTP only. |
| Dynamic Client Registration | Deprecated. We are a resource server and register no clients. |
| `subscriptions/listen`, list-changed notifications | Our tool, prompt and resource sets are fixed for the life of the process. |
| `x-mcp-header` tool parameter headers | Optional. No gateway here routes on tool arguments. |
| Events extension | We have no upstream event sources to expose. |
| MCP Apps extension | The main hosts for this server (Claude Code and similar) do not render apps. |
| Skills extension | Beta. The Go SDK package is unreleased. It would repeat the 10 MCP prompts we ship. Revisit when a client we use reads `skills/list` (issue #935). |
| Enterprise-Managed Authorization, OAuth Client Credentials | These tokens are ordinary audience-restricted JWTs, which the validator already accepts. No server code is needed. |

## Keeping this current

Every test name in this file is checked against the source by `TestComplianceDocNamesRealTests`, so a renamed or deleted test fails the build. When the spec moves, start from the changelog, add rows, and link the issue that tracks any gap.
