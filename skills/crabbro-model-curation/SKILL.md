---
name: crabbro-model-curation
description: >-
  Evaluate, admit, protocol-scope, or evict LLM and Decision models across
  Crabbro gateway plans and routes using six causal criteria: strict elite
  capability bar (zero pool dilution), intra-family generation Pareto check,
  stateful multi-tool loop fitness, subscription and channel economics,
  live entitlement and schema-grammar probing, and production usage.db
  telemetry. Use when a new model ships, refreshing gateway plans/routes,
  diagnosing upstream 400/403/429 failures, or tuning gateway cost-efficiency.
---

# Crabbro Gateway Model Curation

At any point in time, **only a small handful of models meet the bar for agentic software engineering or calibrated System-1 decisions**. Gateway curation is subtraction first: curate **declarative pool membership** (subscriptions, model admissions, `billing`, `limits.windows`/`reservePct`, `fallback: true`, and `route.priority`) and let Crabbro's `balanced` router enforce policy ordering automatically through its strict 5-band partition and log shadow pricing. Never dilute pool quality with weaker models just because a plan has unused quota.

## Hard Guardrail - Never Evict on Transient Unavailability (Non-Negotiable)

This guardrail overrides any quota, telemetry, or cost signal below.

- **NEVER evict, remove, or disable a model, plan, or route target because of transient unavailability** - including HTTP `429`, 5h/weekly/monthly quota window exhaustion, cooldown, temporary upstream outage, or temporary local container/runtime disconnect.
- **NEVER strip healthy targets from a gateway route to work around downstream routing or family-overlap bugs.** Fix the router, route contract, or protocol normalization instead; deleting valid targets hides the bug and shrinks capacity.
- **Transient runtime unavailability vs. permanent structural eviction**:
  - *Transient runtime unavailability* is handled automatically by Crabbro navigation and model/plan cooldown until the quota window resets or the upstream/runtime reconnects. Declare the capacity (`billing`, `limits.windows`, `reservePct`, `fallback: true`) so the router cools the lane down; never edit pool membership in reaction to a live `429`, an exhausted window, or a disconnected runtime.
  - *Permanent structural eviction* is the only valid reason to remove a target: generational obsolescence (Pareto-dominated by a newer sibling, Gate 2), capability failure (Gate 1), permanent protocol deprecation (endpoint or vendor removal), or explicit user removal. Confirm the cause is structural - not a live outage - before editing any plan or route.

## Step 0 · Inspect Live Quotas, Telemetry, and Release Facts

1. **Run the gateway quota and telemetry auditor** and inspect live plan billing/lane state:
   ```sh
   python3 ./scripts/audit-models.py
   crabbro gateway plans --pretty
   ```
   (Run `audit-models.py` from `skills/crabbro-model-curation/`, or pass `--db ~/.crabbro/gateway/usage.db`.)
2. **Verify release generation and agentic benchmarks (web search required for new/unfamiliar IDs)**:
   Confirm official release date, architecture revision, parallel tool-calling support, and standing on **Coding Agent Index** / **Decision Index** / **SWE** evaluations. Never infer capability from training-cutoff memory or `-pro` / `-max` / `-flash` name suffixes.

---

## The 6 Causal Criteria for PICK vs. BAN

Evaluate every `(plan, model, protocol)` -> `route` candidate through these six gates in order. **Gate 1 is an absolute filter**: cheapness or idle quota never rescues a model that fails Gate 1.

### 1. Elite Capability Bar First — Zero Quality Dilution

- **Why Pool Dilution Costs More Than It Saves**: Most models returned by upstream `GET /v1/models` endpoints are legacy, niche, or trailing variants. Adding weaker models into a `balanced` route lowers reliability to the weakest candidate, causing downstream verification failures and multi-round rework that burns more wall-clock time and quota than using an elite model once.
- **Causal Rules**:
  - **BAN** any model whose real-world agentic coding, reasoning, or calibrated decision accuracy trails the top tier for that route—**even when its subscription sits at 99% unused headroom**.
  - **Metered Fallback Plans**: Keep qualified pay-as-you-go fallback plans **enabled** with `billing: { kind: pay-as-you-go, cycle: usage, allowance: metered }`. On `balanced` routes, Crabbro isolates metered plans strictly in Band 4 (`metered`), so they remain untouched while any flat-rate subscription or non-metered fallback is eligible—no need to toggle `enabled: false` to prevent leakage. Disable a plan only when its models fail Gate 1 or its credentials are retired.
  - **Redundancy Without Dilution**: Build high availability by mapping **the same few elite models across multiple independent subscription plans** (for example, `glm-5.4` across `zcode` + `opencode-go` + `commandcode`, or `deepseek-v4.1-flash` across `opencode-go` + `commandcode` + `zenmux`), never by padding routes with inferior sibling models.

### 2. Intra-Family Pareto Dominance (Generation & Architecture > Name Suffix)

- **Anti-Suffix-Heuristic Rule**: Vendors routinely ship a newer minor-generation `-flash` or new architecture that outperforms an older `-pro` or `-max` while using a fraction of the KV cache and compute weight (for example, an asymmetric CED `V4.1-Flash` revision with native parallel tool calling superseding an older dense-active `V4-Pro` release).
- **Causal Rule**:
  - Within each model family, compare `(release_generation, agentic_coding_quality, parallel_tool_calling, KV_cache_footprint, TTFT, post_TTFT_tok_s, subscription_quota_burn_weight)`.
  - **BAN** any intra-family model that is Pareto-dominated by a newer sibling, regardless of `pro` or `max` naming.

### 3. Stateful Multi-Tool Loop Fitness

Gateway coding routes serve 15–40 turn agent loops carrying 30+ tool schemas and large cached repository prefixes, not single-turn chat prompts.

- **PICK** models with:
  - Native **parallel tool calling** and strict JSON argument fidelity across 30+ schemas;
  - Reliable **Prompt Cache** hit behavior (`cache_read_tokens`) and low instruction drift at 64K–200K+ tokens;
  - Interactive loop speed (`TTFT` + post-TTFT `tok/s`) that avoids compounding multi-minute stalls across dozens of tool turns.
- **BAN** models that serialize tool calls one-by-one, drift in long tool loops, or reject standard JSON Schema constructs that cannot be normalized cleanly.

### 4. Declarative Pool Facts vs. Router-Enforced Ordering

Separate **human facts** (what you declare in YAML) from **policy ordering** (what Crabbro's `balanced` router enforces automatically). Do **not** set `target.priority` or `target.weight` on `balanced` routes—they are deprecated and ignored (non-fatal warnings emitted during validation). Reserve `target.priority` solely for `strict-failover`, `direct:`, and legacy presets.

- **Declarative Facts Maintained by Curation**:
  1. `plan.billing` — economic class (`recurring`, `expiring`, `rollover`, `metered`). Metered plans always sit in Band 4 (`metered`) on `balanced` routes.
  2. `plan.limits.windows` (`mode: hard | soft`) and `plan.limits.reservePct` — capacity and trunk-reservation floors. Soft-exhausted flat-rate pools enter Band 2 (`soft_exhausted`) instead of being skipped straight to metered Band 4.
  3. `route.priority` (lower = more important) — cross-route importance so lower-priority pools reserve headroom for strictly higher-priority routes (for example, `decision` < `advisor` / `review-*` < `bulk` / `worker`).
  4. `targets[].fallback: true` — off-contract or cross-family fallback membership (**orthogonal to `plan.billing`**). Non-metered fallback targets sit in Band 3 (`fallback`), ahead of metered Band 4, and never claim cross-route reserves.

- **Strict 5-Band Order Enforced on `balanced` Routes**:
  1. Band 0 (`primary`) — non-metered, non-fallback, healthy, above reserve floor.
  2. Band 1 (`reserved`) — non-metered, non-fallback, at/below reserve floor `R` (protects higher-priority routes).
  3. Band 2 (`soft_exhausted`) — non-metered, non-fallback, local `mode: soft` window exhausted (beats fallback and metered).
  4. Band 3 (`fallback`) — non-metered, `fallback: true` (e.g., cross-family fallback like `review-moonshot` -> `minimax-cn`).
  5. Band 4 (`metered`) — `plan.billing.IsMetered()` (sub-ordered `!fallback < fallback`, `!softExhausted < softExhausted`).

- **Channel Selection Guidelines**:
  - **Expiring prepaid windows / reset coupons (<24h with proven headroom)** — favored automatically by Crabbro's logarithmic expiry rebate (suppressed on shared reserved pools when headroom is unobserved or stale).
  - **Flat-rate / periodic coding subscriptions (`$0` marginal cash cost)** — primary serving pool (Band 0/1/2).
  - **Cross-family non-metered fallbacks** — mark `fallback: true` (Band 3), orthogonal to `billing`.
  - **Low-cost native direct APIs** — primary where no subscription covers the family (e.g., native `gemini-decisions` on a `strict-failover` `decision` route); on `balanced` generative routes, declare `billing: { kind: pay-as-you-go, cycle: usage, allowance: metered }` (Band 4) with zero `priority`/`weight`.
  - **High-markup third-party pay-per-token relays** — **BAN** whenever flat-rate subscriptions already cover the same model family.

- **Per-Provider Selection Playbook**:
  - **Treat each provider as a wallet with its own exchange rate.** Spend shared quota or credit pools (`commandcode`, Token Pass, gifted subscription monthly allowances) where their effective leverage per dollar is highest—do not burn credit-capped multi-model subscriptions on expensive closed-source models when open-weight elites deliver far more throughput per credit. For example:
    - `commandcode`: stick to high-leverage open-weight models (`minimax/minimax-m4`, `deepseek/deepseek-v4.1-flash`, `moonshotai/Kimi-K3.2-Flash`, `z-ai/glm-5.3-flash`) rather than draining the credit pool on closed-source models like `claude-sonnet-5-5`.
    - OpenAI gifted monthly allowance: spend on `gpt-6.2-sol` rather than `gpt-6.1-terra`.
  - **Optimize cost per accepted change / successful delivery**, never raw `$/1M` tokens. Prefer a higher-tier model at `medium`/`high` effort over a weaker model pushed to `max`/`xhigh`.
  - **Benchmark the `(Provider, Model)` pair**, not the model name: verify prompt-cache hit behavior, native protocol support, TTFT, and task success rate per provider endpoint.
  - **Keep pay-as-you-go plans lean**: retain only necessary current models and remove stale or idle placeholders (such as `gemini-2.5-flash`).

- **Structured Billing Metadata (`billing`)**:
  Record commercial terms in `~/.crabbro/gateway/plans/<id>.yaml` (or via CLI) so audits and the router distinguish plan economics without guessing. All four fields are optional (`schemas/gateway-plan.v1.json`):
  - `kind`: `subscription` | `token-pass` | `credit` | `pay-as-you-go` | `custom`
  - `cycle`: `hourly` | `daily` | `weekly` | `monthly` | `quarterly` | `annual` | `one-time` | `usage` | `custom`
  - `allowance`: `recurring` | `expiring` | `rollover` | `metered`
  - `expiresAt`: RFC3339 timestamp string

  ```sh
  crabbro gateway plans set <plan> --kind token-pass --cycle one-time --allowance expiring --expires-at 2026-12-31T00:00:00Z
  crabbro gateway plans set <plan> --kind credit --allowance expiring --expires-at 2026-12-31T00:00:00Z   # or --allowance rollover
  crabbro gateway plans set <plan> --kind subscription --cycle monthly --allowance recurring
  crabbro gateway plans set <plan> --kind pay-as-you-go --cycle usage --allowance metered
  crabbro gateway plans show <plan> --pretty
  ```

  Omitted flags preserve existing billing fields; an empty string (e.g., `--expires-at ""`) clears that field, and `--clear-billing` removes the entire `billing` block (mutually exclusive with individual billing flags). Common shapes: expiring `token-pass`, gifted `credit` (`expiring` with `expiresAt` or `rollover`), recurring `subscription`, and `pay-as-you-go`. On `balanced` routes, `metered` (or `pay-as-you-go` without `allowance`) isolates the plan strictly in Band 4 (`metered`) rather than adding a small toll floor; `recurring` (or `subscription` without `allowance`) adds a modest rebate floor (`-0.3s` fastest / `-0.7s` economy) when healthy and not inside a reserved/unobserved pool; and non-rollover, non-metered plans with `expiresAt` inside 30d earn a logarithmic expiry rebate scaled by remaining usable capacity (suppressed when exhausted, or when headroom is unobserved/stale on a shared reserved pool). On non-`balanced` presets, `metered` keeps the legacy `-0.05` score bias and `recurring` keeps `+0.05`.

### 5. Gateway Route Specialization

Keep each Crabbro route focused on its contract:

- **`advisor`**: Top frontier reasoning and architecture models only, `preset: "balanced"`, replicated across ≥3 flat-rate subscriptions.
- **`worker` & `bulk`**: High-throughput, parallel-tool coding workhorses, `preset: "balanced"`, keeping `bulk` isolated from `advisor` quota.
- **`ui-design`**: Visual and frontend-specialized frontier models—isolated into `ui-design` so they do not crowd general systems `advisor` traffic.
- **`review-<family>`**: Strict model-family isolation (`review-deepseek`, `review-glm`, `review-moonshot`, etc.) with **≥2 independent subscription plans per family** so single-plan 5-hour exhaustion never breaks cross-family review availability.
- **`decision`**: Native zero-output-token Decisions APIs (`gemini-decisions` `gemini-decision-2` -> `openai-decisions` -> `typesafe-jev`) ahead of generative emulation.

- **Background Workloads (`:background` / `economy` Profile)**:
  Route latency-insensitive jobs on the same base route using the `:background` suffix on virtual model names (e.g., `worker:background`, `advisor:background`—stripped before matching; literal `plan/model` addresses stay intact), the `X-Crabbro-Urgency: background` header, or Workcells `urgency: "background"`. On `balanced` routes this selects the `economy` navigation profile:
  - Compresses `etaWeight` from `1.0` (`fastest`) to `0.4` (`economy`);
  - Amplifies the logarithmic shadow price from `K+=4/cap+=12s, K−=1/cap−=4s` (`fastest`) to `K+=6/cap+=18s, K−=4/cap−=18s` (`economy`), strongly braking hot pools and soaking spare expiring quota;
  - Adds a negative `ReservationSec` discount (`-0.5 * max(0, BaseETASec - minBaseETA)`) so slower eligible lanes absorb background traffic while low-TTFT fast lanes stay clear for interactive foreground work.
  - Shares the exact same 5-band order, route, tier guard, capability checks, cooldowns, and hard-quota filters—letting high-quota, slightly slower qualified elite lanes take long background jobs without duplicating routes or relaxing quality thresholds. (On non-`balanced` legacy presets, background urgency scales quota score by `1.15`, widens TTFT tolerance to `1.5×`, and gives slower peers up to `+0.25`; `strict-failover` ignores speed and quota pace.)

### 6. Live Entitlement Probe, Group Encapsulation & `usage.db` Telemetry

- **Mandatory Pre-Admission Probe**: Never trust `GET /v1/models` alone. Inject credentials safely (e.g., via `keyref exec` or environment variables—never print plaintext keys) and send a 1-token request **on the exact target protocol (`anthropic`, `openai-chat`, `gemini-decisions`) with representative multi-tool schemas**:
  - `HTTP 403 MODEL_NOT_IN_PLAN` / `402` -> **BAN** on that plan;
  - Works on `openai-chat` but fails on `anthropic` (or vice versa) -> lock `endpoints:` on that model in `plans/<plan>.yaml`.
- **Group Encapsulation Invariant**: Once models are grouped behind a Crabbro route, single-vendor quota exhaustion, `429`, or dialect `400` (`vendor_rejection`) must be absorbed inside Crabbro via tool-schema normalization, multi-vendor failover, and model-scoped cooldown—never leaked to callers when healthy candidates remain.
- **Production Telemetry Referee (`usage.db`)**: Measure `TTFT` and **pure post-TTFT generation `tok/s`** (`(output_tokens + reasoning_tokens) * 1000 / gen_ms`) separately—never misclassify high reasoning `effort` token volume as slow token throughput.

---

## Verification After Editing Gateway Plans or Routes

```sh
crabbro gateway reload
crabbro gateway plans --pretty
crabbro gateway preview -model advisor -protocol anthropic -tools -pretty
crabbro gateway preview -model worker -protocol anthropic -tools -pretty
crabbro gateway preview -model worker:background -protocol anthropic -tools -pretty
crabbro gateway preview -model ui-design -protocol anthropic -tools -pretty
crabbro gateway preview -model decision -protocol typesafe-jev -pretty
```

Confirm `{"complete":true,"diagnostics":null}` (with no unexpected blocking errors; watch for deprecation warnings if any `balanced` route still sets `target.priority` or `target.weight`), populated `billing:` metadata where known, `profile=economy` on the `:background` preview, `band=primary|reserved|soft_exhausted|fallback|metered` ordering on `balanced` routes, zero filler or superseded models, proper `endpoints:` scoping, metered plans isolated in `band=metered`, and ≥2 healthy plans per active route.
