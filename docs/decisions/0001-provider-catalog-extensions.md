# ADR 0001: Provider Catalog Extensions, Plan Inheritance, and Plugin Parity

- **Status:** Proposed (M1 Architecture & Design)
- **Date:** 2026-12-18
- **Goal:** `crabbro-provider-catalog-extensions`
- **Related:** [Gateway Design](../design/gateway.md), [Plugin Design](../design/plugins.md), [Model Curation](../../skills/crabbro-model-curation/SKILL.md)

## Context & As-Built Findings

Crabbro already has a provider package (`internal/gateway/provider`), declarative per-file plan configuration (`internal/gateway/config`), and a plugin runtime (`internal/plugin`). However, cross-checking the current implementation reveals four structural gaps that force verbose `plans/*.yaml` files, scatter vendor logic across `executor`, and leave plugin providers as second-class metadata:

1. **Under-specified catalog metadata (`internal/gateway/provider/provider.go`):**
   - `ProviderSpec` only carries a single `DefaultBaseURL string`, `DefaultEndpoints []string`, `DefaultModels []string`, and `PluginAuthMethods []AuthMethodSpec`.
   - Multi-endpoint providers (e.g., `zcode` with distinct paths for `anthropic` vs `openai-chat`) cannot declare per-protocol `baseUrl`, `authHeader`, `authPrefix`, `apiVersion`, `headers`, or transforms.
   - `DefaultModels` is a flat `[]string` with no per-model protocol list (`endpoints`), `tier`, `codingScore`, `contextWindow`, `maxOutputTokens`, `cacheTtl`, `capabilities`, `extraBody`, or transforms. Most built-ins (`zcode`, `minimax-cn`, `kimi-code-cn`, `xiaomi`, `opencode-go`, `zenmux`, `commandcode`, `vercel`) do not even populate `DefaultBaseURL` or `DefaultEndpoints`.

2. **Two-tier `Registry` & unwired plugin execution (`internal/gateway/provider/`, `internal/plugin/`, `cmd/crabbrod/`):**
   - `Registry` stores built-ins in `modules []Module` (`moduleIndex`) and plugins in `plugins map[string]registeredProvider` (which holds `ProviderSpec` data only, never a `Module`).
   - `Registry.Resolve` only searches `r.modules`; `r.plugins` is visible only to `List()` and `Lookup()`. Plugin providers cannot supply `RequestAdapter`, `QuotaProber`, or `ResetRedeemer` behavior.
   - `plugin.Manager.RegisterPluginProviders` (`internal/plugin/provider.go`) is only called in `internal/plugin/provider_test.go`—not wired in `cmd/crabbrod/main.go` or `internal/gateway/gateway.go`. Similarly, `executor.authenticator` (`internal/gateway/executor/authenticator.go`) only constructs `keyAuthenticator` or `siwcAuthenticator`; `provider.PluginAuthenticator` is never instantiated on the gateway execution path.
   - `cmd/crabbro/cmd_gateway_auth_provision.go` hardcodes `p.ID == "openai"` for OAuth (`OAuthSIWC`) and runs in a CLI process separate from `crabbrod` without plugin-registered providers loaded.

3. **Boilerplate-heavy Plan schema & validation (`internal/gateway/config/`, `schemas/gateway-plan.v1.json`):**
   - `gateway-plan.v1.json` (mirrored in `internal/gateway/config/gateway-plan.v1.json`) unconditionally requires `endpoints` (`minProperties: 1`), `endpoint.baseUrl`, and `models` as an object map (`minProperties: 1`). (`modelSpec.endpoints.maxItems` is also `6` despite `AllProtocols` having 7 protocols.)
   - `ValidatePlanBytes` and `config.Store` do not consult `provider.Registry` to materialize provider endpoints or model defaults. Users must repeat endpoints, capabilities, and limits per plan.

4. **Vendor-specific leaks outside `internal/gateway/provider`:**
   - `internal/gateway/executor/attempt.go` hardcodes `api.commandcode.ai` and paths `/v1/chat/completions`, `/v1/responses`, `/v1/messages` in `isCommandCodeGeneration` / `ensureCommandCodeSession`, plus a special-case re-copy of `X-Claude-Code-Session-Id` after `stripSourceProtocolHeaders` on Anthropic-bridged requests.
   - `internal/gateway/executor/attempt.go` hardcodes `!strings.EqualFold(upReq.URL.Hostname(), "api.anthropic.com")` before invoking `codec.NormalizeAnthropicCompatibleMessages` and `codec.NormalizeAnthropicCompatibleTools`.
   - `internal/gateway/executor/output_limit.go` sets `fallbackMaxOutputTokens = 131072` ("Zcode ceiling") globally when model metadata is absent.
   - `internal/gateway/provider/quota_helpers.go` retains a legacy hardcoded `ResolveProvider(id, credential)` table alongside `Registry.Resolve`.

---

## 1. Frozen Hard Invariants

1. **Minimal Declarative Plan Ownership:**
   A Plan targeting a registered Provider requires only `version`, `id`, one login (`credential` or `siwc`), `provider`, and the explicitly enabled `models` (list of model IDs or override map). Unspecified `endpoints` and cataloged model metadata materialize deterministically from the Provider at config load/validation time; explicit Plan/Model fields only override differences.
2. **Single Provider Ownership of Vendor Defaults & Hooks:**
   All vendor-owned default protocol endpoints, model protocol catalogs, capability/parameter defaults, quota probes, reset-coupon redeemers, and vendor-specific request/header/attempt hooks (including `CommandCode-Session-Id` injection and `X-Claude-Code-Session-Id` preservation) belong exclusively to `internal/gateway/provider` (or registered plugin modules) keyed by resolved `ProviderID`—never hardcoded hostname/path switches in `executor` or duplicated vendor lists in `quota_helpers.go`.
3. **Built-in and Plugin Provider Contract Parity:**
   Built-in and plugin-registered providers implement the same `Module` contract and resolve through a single unified `Registry` (`LookupModule` / `Resolve` / `List`). There is no second-class `Spec`-only plugin store: catalog defaults, request/attempt adaptation, quota probing, and auth lifecycle hooks are first-class for both.
4. **Core Gateway Invariants Stay Out of Provider Modules:**
   Wire-protocol codecs (`codec`), cross-protocol IR translation (`Bridge`), `Quality × Cache × Quota` routing (`router`), HTTP/SSE failure classification (`ClassifyHTTPFailure`, `ClassifySSEFailure`), semantic decision refusal behavior (`*ir.DecisionRefusalError` passthrough on native `openai-decisions` and `422 decision_refusal` on bridged paths without `upstream_unavailable`, retry, or health penalty), signature-provenance stripping, and pre-commit failover/SSE peek remain owned by `codec`/`router`/`executor`. Provider hooks cannot alter failure/refusal classification, commit HTTP responses directly, or mutate protected auth/framing headers.
5. **Backward Compatibility & Zero-Leak Credential Isolation:**
   Every existing valid `plans/*.yaml` (with or without `provider:`) remains valid without modification. Single-login Plan isolation (`oneOf: [credential, siwc]`) and SIWC pinning (`https://api.openai.com/v1`, `openai-responses`, no `proxyUrl`) remain enforced. Secrets stay in `~/.crabbro/secrets/` (`0600`) and never appear in provider catalogs, materialized `Snapshot`s, plugin RPC responses, or error diagnostics; all plugin outputs and protected headers remain scrubbed and enforced in Go.

---

## 2. Provider Contract & Ownership Boundaries

### 2.1 Dependency Rule
`internal/gateway/config` may import `internal/gateway/provider`, and `internal/gateway/provider` may import `internal/gateway/protocol`, `internal/transform`, and `pkg/api`, but `provider` **must not** import `config`, `router`, `executor`, or `codec`. Catalog defaults (`EndpointDefault`, `ModelDefault`, `CapabilitiesPatch`) live in `provider` using shared types (`transform.Spec`, `transform.ResponseSpec`) so `config` materializes them without circular imports.

### 2.2 Composable `Module` Capabilities (Avoiding a God Interface)
`Module` stays minimal (`Spec() ProviderSpec`), composed with orthogonal optional capability interfaces in `internal/gateway/provider`:

| Capability Interface | Owner / Caller | Responsibility | Non-Responsibility |
| --- | --- | --- | --- |
| `Module` (`Spec() ProviderSpec`) | `config`, `quota`, `cmd/crabbro`, `api` | Declares identity, `DisplayName`, `AuthMethods`, `Endpoints` map (`protocol -> EndpointDefault`), `Models` map (`model -> ModelDefault`), and optional `Quirks` (e.g., `NativeAnthropic` opt-out of compatible normalization). | Does not carry credentials, secret refs, or per-plan limits/routes. |
| `Matcher` (`Match(TargetContext) bool`) | `Registry.Resolve` (fallback only) | Heuristic matching for legacy plans that omit `provider:` (matching `PlanID`, `CredentialRef`, `Endpoints`). | Never overrides an explicit `Plan.Provider`; never used during `ValidatePlanBytes` catalog inheritance. |
| `AttemptAdapter` (`AdaptAttempt(ctx AttemptContext, req *AttemptInput) error`) | `executor.prepareUpstreamRequest` | Mutates outbound attempt `Body` and non-protected `Headers` using read-only `TargetContext`, `IngressProtocol`, `IngressHeaders` (session hints prior to bridge stripping), and per-request `AttemptState` (e.g., CommandCode retry-shared UUID). Supersedes/wraps `RequestAdapter`. | Cannot read raw secrets, set protected auth/framing headers, alter target URL host/scheme to bypass `EndpointSpec`, write HTTP responses, or influence retry/cooldown classification. |
| `QuotaProber` (`ProbeQuota(...)`) | `internal/gateway/quota` | Queries remote account/subscription quota using `TargetContext` + Go-resolved key via `ValidateQuotaBaseURL` and no-redirect HTTP client, returning sanitized `api.RemoteQuotaJSON` / `SanitizedQuotaError`. | Never executes on the request hot path; never leaks URLs, headers, or tokens in errors. |
| `ResetRedeemer` (`ListResetCoupons`, `UseResetCoupon`) | `internal/gateway/quota` | Lists and single-shot redeems provider reset coupons (`autoReset`). | Never leaks coupon IDs outside `quota`; never blindly retries `/use`. |
| `AuthenticatorProvider` (declares `AuthMethodSpec` + optional `AuthRPC` / `SIWC`) | `executor.authenticator`, `cmd/crabbro` | Built-in `api-key` / `siwc` or plugin `provider.auth.{prepare,refresh}` scoped to assigned `CredentialRef`. | Never receives unrelated credentials; `siwc` retains `DecisionAllowed() == false` and OpenAI endpoint pinning. |

**Why `AttemptAdapter` replaces body-only `RequestAdapter`:**
`CommandCode-Session-Id` (`executor/attempt.go:167-174, 210-248`) requires (a) checking `CommandCode` generation paths (`/v1/chat/completions`, `/v1/responses`, `/v1/messages`, excluding `/v1/messages/count_tokens`), (b) preserving `X-Claude-Code-Session-Id` across Anthropic cross-protocol header stripping, (c) normalizing/falling back via `codec.ValidSessionID` + `sel.Signals.SessionKey` or a per-request UUID persisted across retries in `AttemptState`, and (d) setting the `CommandCode-Session-Id` header. Moving this into `commandcodeModule.AdaptAttempt` removes all CommandCode branches from `attempt.go` while preserving `TestCommandCodeSession` and `TestCommandCodeBridgeSession` semantics. Existing `RequestAdapter` implementations (such as `minimaxModule`) remain supported via a thin adapter until updated.

**Anthropic-compatible normalization boundary:**
Currently `attempt.go:183-191` runs `codec.NormalizeAnthropicCompatibleMessages` and `codec.NormalizeAnthropicCompatibleTools` whenever `EndpointProto == "anthropic"` and hostname != `api.anthropic.com`. In the unified contract, the built-in `anthropic` provider declares `Quirks.NativeAnthropic = true` (skipping compatible rewriting even if proxied/mirrored on a custom baseUrl), whereas other providers (and legacy plans without `provider:` whose `baseUrl` host is not `api.anthropic.com`) retain compatible normalization unless opted out.

**Executor / Codec / Router Boundaries (Preserved):**
- `codec` owns protocol framing, `PatchModelAndExtraBody`, `BuildUpstreamURL`, `InjectUpstreamAuth`/`InjectCredential`, `Bridge` IR translation, `SignatureProvenance`, and `DecodeOpenAIDecisionsResponse` / `DecodeGeminiDecisionResponse` (including detecting `*ir.DecisionRefusalError`).
- `executor` owns `ServeHTTP` / `ExecuteDecision`, `vendorRetry`, `ClassifyHTTPFailure` / `ClassifySSEFailure`, `finishDecisionRefusal` (`200` passthrough on same-protocol `openai-decisions`; `422 decision_refusal` on bridged paths without health penalty or retry), and post-adapter protected-header validation + `transform.Request` / `transform.Response` (`Plan -> Endpoint -> Model`).
- `router` owns target eligibility, capability filtering (`checkCapabilities`, `checkWebSearch`), and `Quality × Cache × Quota` scoring.

### 2.3 Unified Built-in & Plugin Registration / Resolution Path
1. **Single Store in `Registry`:** Replace `r.modules` + `r.plugins` with a single module registry (`modules map[string]Module` + deterministic insertion order for built-ins, sorted IDs for plugins, plus ownership tracking `owner map[string]string` for atomic `RegisterPluginModules` / `UnregisterPlugin`).
2. **Unified `Resolve(TargetContext)`:**
   - If `ctx.ProviderID != ""`: normalize lowercase and look up **exclusively** in `modules[providerID]`. Never fall back to `Matcher` when an explicit `ProviderID` was supplied.
   - If `ctx.ProviderID == ""`: iterate `Matcher`-implementing modules (for legacy quota/reset matching on plans without `provider:`), then `PlanID` exact match.
3. **Plugin `Module` Adapter (`internal/plugin`):**
   - `package.json` `crabbro.providers[]` declares the full `ProviderSpec` (including `endpoints` map, `models` map, `authMethods`, optional declarative `requestTransform`/`responseTransform`, and optional JS runtime flags `hasAttemptHook` / `hasQuotaProbe`).
   - On install (`Manager.Install`) and daemon startup (`cmd/crabbrod/main.go`), `plugin.Manager` validates manifests and registers a `pluginProviderModule` per enabled plugin into the gateway's `provider.Registry`; uninstall/disable atomically calls `UnregisterPlugin(pluginID)` and triggers a config reload/diagnostic refresh if live plans reference the removed provider.
   - **Fast-path vs RPC:** Pure catalog defaults (`endpoints`, `models`, `extraBody`, declarative transforms) resolve directly in Go memory with **zero Node RPC**. Only imperative JS hooks (`providers[id].adaptAttempt`, `providers[id].auth[kind].{prepare,refresh}`, or Go-brokered `probeQuota`) invoke the Node worker over framed Unix-socket RPC with strict timeouts (`<=200ms` for `adaptAttempt`, `5s` for `auth`, `8s` for `probeQuota`) and mandatory Go-side protected-header validation + secret scrubbing.
   - **CLI Parity:** Expose `GET /v1/gateway/providers` on the control API (`internal/api`) backed by the daemon's live `provider.Registry`, with offline CLI fallback to `DefaultRegistry` + `installed.json` declarations so `crabbro gateway auth providers`, `gateway auth login`, and `config validate` behave identically for built-in and plugin providers.

---

## 3. Plan Inheritance & Deep Merge Rules

### 3.1 Precedence Order (Lowest -> Highest)
1. **Runtime / Schema Fallback** (existing Go defaults when unconfigured: e.g., `enabled: true`, `direct.enabled: true`, `timeout.ttft: 5m`, `timeout.idle: 2m`, `cache.ttl: 5m`, `tier: strong`, `codingScore: 0.7`, `capabilities.promptCache: true`, `capabilities.countTokens: true`, `fallbackMaxOutputTokens: 131072`).
2. **Provider Catalog Defaults** (`Provider.Endpoints[proto]`, `Provider.Models[modelID]`).
3. **Plan Explicit Config** (`Plan.Endpoints[proto]`, `Plan.RequestTransform`, `Plan.ResponseTransform`).
4. **Model Explicit Overrides** (`Plan.Models[modelID]` map value or `Plan.ModelOverrides[modelID]`).

*(Note on runtime transforms: `requestTransform` and `responseTransform` continue to execute sequentially in `Plan -> Endpoint -> Model` order as today; inheritance only merges Provider's `EndpointDefault.{Request,Response}Transform` into `Plan.Endpoints[p].{Request,Response}Transform`, and Provider's `ModelDefault.{Request,Response}Transform` into `Plan.Models[m].{Request,Response}Transform`.)*

### 3.2 `models` List vs `modelOverrides`
To make everyday plans concise while keeping `Plan.Models` (`map[string]*ModelSpec`) canonical for `router`, `executor`, `BuildOffloadRules`, and `ValidateCrossFile`:
- `models` accepts **either**:
  - **List form:** `models: [glm-5.4, glm-4.7]` (`minItems: 1`, `maxItems: 128`, unique non-empty strings), OR
  - **Map form (existing):** `models: { glm-5.4: {}, glm-4.7: { endpoints: [openai-chat] } }`.
- `models` is the **sole activation set** of models enabled on the Plan.
- Optional `modelOverrides` (`map[string]*ModelSpec`) is permitted **only** when `models` is in list form:
  - Specifying `modelOverrides` alongside map-form `models` is a validation error (prevents two competing override blocks).
  - Every key in `modelOverrides` **must** appear in `models`; an unreferenced key in `modelOverrides` is a hard validation error (prevents silent typos or unintended model activation).
  - Duplicate entries in list-form `models` are a validation error (no silent deduplication).
- **Uncataloged models** (IDs in `models` absent from `Provider.Models`, or any model on a plan without `provider:`): **accepted** without error. They materialize from explicit overrides + existing runtime fallbacks (in particular, `Capabilities` stays zero `{}` if omitted so legacy `checkCapabilities` semantics remain unchanged).

### 3.3 Deterministic Merge Table

| Field / Kind | Example Fields | Merge Rule | Explicit Empty / `false` / `null` Semantics |
| --- | --- | --- | --- |
| **Top-level `Plan.Endpoints` map** | `endpoints` | If **omitted**, inherit all keys from `Provider.Endpoints` (for `siwc`, filtered to `openai-responses` if provider supports it). If **present**, **User key-set wins** (no unrequested protocols are added from `Provider.Endpoints`); each declared key `p` inherits missing subfields from `Provider.Endpoints[p]`. | An empty object `endpoints: { anthropic: {} }` enables only `anthropic` and inherits its `baseUrl`/defaults from `Provider.Endpoints["anthropic"]`. `endpoints: { p: null }` remains invalid. |
| **Scalar fields** | `baseUrl`, `authHeader`, `authPrefix`, `apiVersion`, `tier`, `codingScore`, `contextWindow`, `maxOutputTokens`, `cacheTtl`, `path`, `pathPrefix`, `unwrapPath`, `extractField` | Explicit non-empty / `>0` / non-nil override wins; omitted inherits Provider value. | `codingScore: 0` (`*float64`) explicitly sets `0.0`. Explicit `""` on `path`/`pathPrefix` overrides inherited path to empty if present (`*string`). |
| **Capabilities (`bool` + `*bool`)** | `tools`, `vision`, `thinking`, `structuredOutput`, `webSearch`, `promptCache`, `countTokens` | Parsed through a presence-aware patch struct (`*bool` for all 7 fields during merge) before materializing `config.Capabilities`. Explicit `true` or `false` overrides Provider default; omitted inherits Provider default. | Explicit `false` disables a Provider-default `true` (eliminating the current plain-`bool` inability to distinguish omitted from `false`). Uncataloged models with omitted `capabilities` remain zero-valued `{}`. |
| **Flat string/any maps** | `Endpoint.Headers`, `Model.ExtraBody`, `Transform.SetHeaders`, `Transform.Query`, `Transform.RenameBodyFields`, `Transform.SetBodyFields` | **Shallow key-level merge:** start with Provider map copy, overlay explicit keys. (No deep nested object merging inside `extraBody` or `setBodyFields`—explicit key replaces Provider key.) | Explicit `null` value in `headers`, `extraBody`, or `query` **deletes** the inherited key from the materialized map (and is stripped from `Endpoint.Headers` / `Model.ExtraBody` before runtime; `query` retains `null` semantics to strip incoming client query params). |
| **Slices (Lists)** | `Model.Endpoints`, `StripHeaders`, `DropBodyFields`, `BodyRewrites` | **Replace wholesale, never concatenate.** Avoids duplicate items, ordering ambiguity, and inability to lock down capabilities. | For `Model.Endpoints`: **omitted (`nil`)** inherits `Provider.Models[m].Endpoints ∩ keys(Plan.Endpoints)` (error if non-empty catalog list has empty intersection with `Plan.Endpoints`); **explicit non-empty list** replaces provider default and must be a subset of `Plan.Endpoints`; **explicit empty `[]`** clears restriction ("all `Plan.Endpoints`", preserving `config_test.go` behavior). For transform slices (`stripHeaders`, `dropBodyFields`, `bodyRewrites`), explicit `[]` clears inherited items. |
| **Unknown YAML fields** | Any unrecognized property | **Hard reject** via Draft 2020-12 `additionalProperties: false` (except `extraBody` and `bodyRewrites.{where,set}` which intentionally accept arbitrary JSON keys). | N/A |

---

## 4. Backward Compatibility & Security Boundaries

### 4.1 Must-Work Existing `plans/*.yaml` Configurations
1. **Providerless hand-written plans:** Full `endpoints:` + `models:` map without `provider:` validate and behave identically; `quota` and `executor` retain `Matcher` fallback when `Plan.Provider == ""`.
2. **Existing plans with `provider:` + full `endpoints:` + `models:` map:** `Plan.Endpoints` preserves the exact set of declared protocol keys (no surprise extra protocols injected); `Plan.Models` merges any omitted metadata from the catalog while honoring every explicit model field, `endpoints: []` ("all plan endpoints"), and uncataloged model IDs.
3. **Existing `siwc` plans:** `oneOf: [credential, siwc]`, `sessionRef != hostIdRef`, `proxyUrl` rejection, and pinning to `openai-responses` at `https://api.openai.com/v1` remain unchanged.
4. **Existing `offload`, `direct`, `limits`, `autoReset`, `quotaReminder`, `requestTransform`, `responseTransform`:** Inherit nothing unexpected from `Provider` and behave identically; `BuildOffloadRules` operates on the materialized `Plan.Models`.

### 4.2 Tightened Validation & Explicit Error Cases
- **Unknown explicit `provider:`** (`plan.Provider != ""` not found in `Registry`): **Hard validation error** on `$.provider` (does not silently fall back to `Matcher`). On daemon startup or plugin disable/uninstall, `config.Store.Reload` preserves `lastValidPlans` where applicable and surfaces diagnostics via `/v1/config/status` and `/v1/gateway/status`.
- **Omitted `endpoints:` without a `provider:` (or with a provider lacking default endpoints):** Hard validation error on `$.endpoints`.
- **Omitted `endpoint.baseUrl` with no `Provider.Endpoints[proto].BaseURL`:** Hard validation error on `$.endpoints.<proto>.baseUrl`.
- **Cataloged model incompatible with `Plan.Endpoints`:** When `Model.Endpoints` is inherited (omitted by user) and `Provider.Models[m].Endpoints ∩ keys(Plan.Endpoints)` is empty, fail validation on `$.models.<m>.endpoints` rather than silently producing an unroutable target.
- **`modelOverrides` misuse:** `modelOverrides` used with map-form `models`, or referencing a model not in `models` list, or duplicate entries in `models` list -> hard validation error.

### 4.3 Security & Privacy Boundaries
- **Zero-leak secrets:** `credential`, `siwc.sessionRef`, and `siwc.hostIdRef` remain secret-store references only. Provider catalogs and materialized `Plan` snapshots never hold plaintext credentials.
- **Protected headers:** `transform.Spec.Validate(protected...)` and `codec.InjectCredential` remain authoritative after any `Provider` default or `AttemptAdapter` runs. Neither built-in defaults nor plugin hooks may set `Authorization`, `Proxy-Authorization`, `x-api-key`, `x-goog-api-key`, `*api-key*`, `*token*`, `Host`, `Content-Length`, `Transfer-Encoding`, or `Endpoint.AuthHeader`.
- **Plugin sandbox & SSRF guards:**
  - `internal/plugin/host.go` currently denies `net.fetch` in `handleBroker`. Plugin `QuotaProber` / `ResetRedeemer` in M3 must either use declarative Go-executed probe specs (validated via `ValidateQuotaBaseURL` and executed by `DefaultQuotaHTTPClient` with redirects disabled and `SanitizedQuotaError`) or an explicit host-mediated fetch with the same URL/SSRF and scrubbing guarantees—never passing raw API keys into JS worker memory.
  - `PluginAuthenticator` (`provider.auth.{prepare,refresh}`) continues to verify plugin/instance enablement and assigned `CredentialRef` authorization (`internal/plugin/provider.go:39-108`) before invoking the host.
- **Decision refusal invariance:** Semantic per-question refusal (`*ir.DecisionRefusalError`) stays classified strictly by `codec`/`executor` and never escalates to `upstream_unavailable`, retry, or plan/model cooling regardless of provider hooks.

---

## 5. M2 / M3 Implementation Slices

| Slice | Scope & Key Packages | Dependencies | Compatibility Guarantee | Minimal Verification |
| --- | --- | --- | --- | --- |
| **M2a: Unified Provider Catalog & `Module` Contract** | `internal/gateway/provider`: extend `ProviderSpec` (`Endpoints`, `Models`, `Quirks`), add `AttemptAdapter` + `AttemptContext` + `AttemptState`, unify `Registry` (single module store, remove `r.plugins` sidecar), populate verified built-in catalogs, retire `quota_helpers.ResolveProvider`. | None | Existing `SpecModule`, `RequestAdapter`, `QuotaProber`, `ResetRedeemer`, and `List`/`Lookup` callers keep working; missing fields retain zero values. | `go vet ./internal/gateway/provider/...` and `go test ./internal/gateway/provider/... ./internal/gateway/quota/...` |
| **M2b: Plan Inheritance, Shorthand `models`, & Materialization** | `schemas/gateway-plan.v1.json`, `internal/gateway/config`: update embedded & top-level schemas (`maxItems: 7`, optional `endpoints`/`baseUrl`, list `models`, `modelOverrides`); implement presence-aware merge & materialization against `*provider.Registry` in `ValidatePlanBytes` / `Store`. | M2a | All existing `plans/*.yaml` pass unchanged; `TestEmbeddedSchemasMatchTopLevelSchemas` passes; `config.Open` defaults to `DefaultRegistry`. | `go test ./internal/gateway/config/...` (including new merge matrix, null-deletion, cap-false override, list/map `models`, and legacy plan tests) |
| **M2c: Executor Vendor Hook Extraction** | `internal/gateway/executor`, `internal/gateway/provider/builtin_commandcode.go`, `builtin_standard.go`: move `CommandCode-Session-Id` & `X-Claude-Code-Session-Id` logic into `commandcodeModule.AdaptAttempt`; replace hardcoded `api.anthropic.com` check with `NativeAnthropic` quirk; enforce post-adapter protected headers. | M2a | Byte-identical behavior for CommandCode, MiniMax, Anthropic, and custom compatible endpoints; decision refusal & vendor rejection unchanged. | `go test ./internal/gateway/executor/... ./internal/gateway/...` (`TestCommandCodeSession`, `TestCommandCodeBridgeSession`, `TestProviderCompatIntegration`, `decision_refusal_test.go`, `vendor_rejection_test.go`) |
| **M3a: Plugin Provider Parity & Daemon/CLI Wiring** | `internal/plugin`, `cmd/crabbrod`, `internal/gateway`, `internal/api`, `cmd/crabbro`, `sdk/plugin`: implement `pluginProviderModule` (declarative catalog + bounded RPC `AdaptAttempt` + Go-mediated `ProbeQuota` + `PluginAuthenticator` wiring in `executor`); wire `plugin.Manager` <-> `provider.Registry` lifecycle; add `/v1/gateway/providers` + CLI & `sdk/plugin/index.d.ts` updates. | M2a, M2b, M2c | Plugins declaring only `uses`/`tools`/`hooks` are unaffected; plugins without `net`/hooks work with zero RPC overhead. | `go test ./internal/plugin/... ./internal/api/... ./cmd/crabbro/...` + integration test executing a full gateway request, auth refresh, and quota probe through a plugin provider |

### M1 Non-Commitments & Follow-Up Assumptions
- **Model metadata accuracy:** M1 specifies the catalog schema and merge contract, not per-model parameter values. Each built-in provider's model IDs, `contextWindow`, `maxOutputTokens`, supported `endpoints`, and `capabilities` must be verified against live probes (`skills/crabbro-model-curation/SKILL.md`) when implementing M2a.
- **Out of scope for M2/M3:** Desktop/Web UI (`crabbro-ui`, `crabbro-web`) visual diffing of inherited vs overridden plan fields, new credential storage systems, and automatic upstream `/v1/models` scraping.
- **Hot-path RPC latency:** M3a assumes imperative JS `adaptAttempt` hooks are rare and bounded (`<=200ms`), while routine plugins use declarative catalog `extraBody` / `requestTransform` with zero RPC; actual Node worker overhead should be benchmarked in M3a.
