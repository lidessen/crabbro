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

At any point in time, **only a small handful of models meet the bar for agentic software engineering or calibrated System-1 decisions**. Gateway curation is subtraction first: admit only proven elite models for each route's workload, achieve failover resilience by **replicating those same elite models across multiple flat-rate subscriptions**, and never dilute pool quality with weaker models just because a plan has unused quota.

## Step 0 · Inspect Live Quotas, Telemetry, and Release Facts

1. **Run the gateway quota and telemetry auditor**:
   ```sh
   python3 ./scripts/audit-models.py
   ```
   (Run from `skills/crabbro-model-curation/`, or pass `--db ~/.crabbro/gateway/usage.db`.)
2. **Verify release generation and agentic benchmarks (web search required for new/unfamiliar IDs)**:
   Confirm official release date, architecture revision, parallel tool-calling support, and standing on **Coding Agent Index** / **Decision Index** / **SWE** evaluations. Never infer capability from training-cutoff memory or `-pro` / `-max` / `-flash` name suffixes.

---

## The 6 Causal Criteria for PICK vs. BAN

Evaluate every `(plan, model, protocol)` -> `route` candidate through these six gates in order. **Gate 1 is an absolute filter**: cheapness or idle quota never rescues a model that fails Gate 1.

### 1. Elite Capability Bar First — Zero Quality Dilution

- **Why Pool Dilution Costs More Than It Saves**: Most models returned by upstream `GET /v1/models` endpoints are legacy, niche, or trailing variants. Adding weaker models into a `balanced` route lowers reliability to the weakest candidate, causing downstream verification failures and multi-round rework that burns more wall-clock time and quota than using an elite model once.
- **Causal Rules**:
  - **BAN** any model whose real-world agentic coding, reasoning, or calibrated decision accuracy trails the top tier for that route—**even when its subscription sits at 99% unused headroom**.
  - **Dormant / Pay-on-Use Plans**: Usage-metered or token-pack plans whose models have fallen behind and incur zero cost when idle must remain **disabled (`enabled: false`)** rather than activated because telemetry shows low usage.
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

### 4. Channel Economics, Quota Burn Weight & Navigation Tolls

Even inside flat-rate subscriptions, providers meter 5-hour and weekly windows by underlying compute cost. Bloated models burn through shared windows prematurely.

- **Channel Priority Order**:
  1. **Expiring prepaid windows / reset coupons (<24h with proven headroom)** — favored automatically by Crabbro's Navigation expiry rebate.
  2. **Flat-rate / periodic coding subscriptions (`$0` marginal cash cost)** — primary serving pool (`priority: 10..40`, `weight: 20..50`).
  3. **Low-cost native direct APIs** — primary where no subscription covers the family (e.g., native `gemini-decisions` at `$0.10/1M input, $0 output`); **emergency last-resort anchor** on `balanced` generative routes (`priority: 200, weight: 0.01`, which applies maximum positive `priorityBiasSec` toll so pay-per-token balance is untouched while subscriptions are healthy).
  4. **High-markup third-party pay-per-token relays** — **BAN** whenever flat-rate subscriptions already cover the same model family.

### 5. Gateway Route Specialization

Keep each Crabbro route focused on its contract:

- **`advisor`**: Top frontier reasoning and architecture models only, `preset: "balanced"`, replicated across ≥3 flat-rate subscriptions.
- **`worker` & `bulk`**: High-throughput, parallel-tool coding workhorses, `preset: "balanced"`, keeping `bulk` isolated from `advisor` quota.
- **`ui-design`**: Visual and frontend-specialized frontier models—isolated into `ui-design` so they do not crowd general systems `advisor` traffic.
- **`review-<family>`**: Strict model-family isolation (`review-deepseek`, `review-glm`, `review-moonshot`, etc.) with **≥2 independent subscription plans per family** so single-plan 5-hour exhaustion never breaks cross-family review availability.
- **`decision`**: Native zero-output-token Decisions APIs (`gemini-decisions` `gemini-decision-2` -> `openai-decisions` -> `typesafe-jev`) ahead of generative emulation.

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
crabbro gateway preview -model advisor -protocol anthropic -tools -pretty
crabbro gateway preview -model worker -protocol anthropic -tools -pretty
crabbro gateway preview -model ui-design -protocol anthropic -tools -pretty
crabbro gateway preview -model decision -protocol typesafe-jev -pretty
```

Confirm `{"complete":true,"diagnostics":null}`, zero filler or superseded models, proper `endpoints:` scoping, emergency pay-per-token anchors ranked last (`W < 0`), and ≥2 healthy plans per active route.
