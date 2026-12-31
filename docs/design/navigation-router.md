# Navigation Cost Router (GPS Model)

Status: Implemented  
Date: 2026-12-15  
Scope: Dynamic routing inside `internal/gateway/router` for `balanced` routes, plus the `navCost` explanations in `gateway why` / `gateway preview` and the per-lane `nav` snapshots in `gateway plans`.

Cross-references: [gateway.md](./gateway.md), [ui-api.md](./ui-api.md), [gateway-route.v1.json](../../schemas/gateway-route.v1.json).

---

## 1. Motivation

The legacy `Quality × Cache × Quota` utility scorer mixes unitless weights (`0.3`, `1.2`, `1.5`, …) that are hard to reason about: a 3.3 s TTFT on a hot window vs a 1.2 s TTFT on an idle one, three concurrent requests saturating a lane, or a warm prompt cache worth keeping are all expressed in incompatible numbers. Operators reading `gateway why` see a weighted sum with no intuitive meaning.

The navigation model prices **every candidate `(plan, model)` lane in one unit: equivalent travel time in seconds (`TotalCostSec`)**. Lower is better. Like a GPS router, it starts from the free-flow ETA and adds queueing for live traffic, tolls/rebates for quota pressure, a decaying incident surcharge, and a negative saving for staying in a lane that already holds the session's prompt cache.

```
                ┌───────────────────────────────────────────────────────────────┐
                │  etaWeight·BaseETASec   etaWeight = 1 (fastest) / 0.4 (economy)│
                │  + QueueSec             convex penalty for live inFlight load │
                │  + QuotaTollSec         log shadow price (toll / rebate)      │
                │  + IncidentSec          decaying error EWMA + demotion        │
                │  + CrossProtocolSec     bridge overhead under preferNative    │
                │  + PriorityBiasSec      0 on balanced; bounded on legacy      │
                │  + CacheSavingSec       signed: ≤0 (warm-cache + tool-loop pin)│
                │  + TierGuardSec         demand-tier contract guard            │
                │  + ReservationSec       signed: ≤0, economy fast-lane reserve │
                │  ─────────────────────────────────────────────────────────────│
                │  = TotalCostSec         signed sum, equivalent seconds, lower │
                └───────────────────────────────────────────────────────────────┘
```

The model applies to **`balanced` routes** (the default). The other presets are unchanged: `quality-first`, `burn-expiring`, and `strict-failover` keep ranking by the legacy `Scores.Total`, and `count_tokens` is always exempt from navigation ranking. Every eligible candidate on every preset still receives a `NavCost` breakdown for explainability, so `gateway why` and `gateway plans` work uniformly.

## 2. Cost components

All components are seconds. Zero means the lane is neutral; negative means a saving.

| Field | Wire | Formula / source |
|---|---|---|
| `BaseETASec` | `baseEtaSec` | `TTFTEWMA/1000 + navEstOutputTokens / OutputTokPerSecEWMA`, with neutral defaults (`1.0 s`, `40 tok/s`) blended in by a 30-minute EWMA half-life for throughput and TTFT. `navEstOutputTokens = 500` prices one typical coding turn. |
| `QueueSec` | `queueSec` | `navQueueScaleSec · load²`, `load = inFlight / laneConcurrency` (`laneConcurrency` defaults to `8`, `navQueueScaleSec = 12`). Convex so bursts fan out across sibling lanes (**anti-herding**). |
| `QuotaTollSec` | `quotaTollSec` | Closed-form logarithmic shadow price from the bottleneck pace ratio `rho = r_eff / tau`: for `rho < 1` (overspeed), `toll = min(cap+, −K+ · ln(rho))`; for `rho > 1` (surplus on expiring windows with `≥ 10%` remaining, inclusive of the exact 10% / 90%-used boundary), `rebate = −min(cap−, K− · ln(rho))`. Windows with unknown headroom are skipped. Rolling/rollover windows stay neutral when healthy (`rho ≥ 1`) and participate once braking or inside reservation overflow. Recurring non-rollover subscriptions receive a modest rebate floor (`−0.3 s` fastest / `−0.7 s` economy) when healthy. The metered toll floor (`+0.8 s` / `+1.2 s`) is **ablated on `balanced` routes** (strict Band 4 handles economics) and retained only for non-`balanced` explainability and route-independent `gateway plans`. Under cross-route reserve hygiene (`reserve > 0`), rebates are clamped to `tollSec ≥ 0` whenever quota headroom is unobserved or stale. |
| `IncidentSec` | `incidentSec` | `navIncidentScaleSec · ErrorEWMA` plus `navDemotedSec` while the lane is temporarily demoted for repeated `400`/`403`-class failures. The error EWMA has a 5-minute half-life. The window for repeated bad requests (`badRequestWindow`) remains 5 minutes. There is **no permanent hard circuit breaker**. Cooling lanes are rejected in Stage 3 instead. |
| `CrossProtocolSec` | `crossProtocolSec` | `navCrossProtocolSec` when the endpoint protocol differs from the ingress protocol and `preferNativeProtocol` is on. |
| `PriorityBiasSec` | `priorityBiasSec` | **`0` on `balanced` routes** (`target.priority` and `target.weight` are retired and inert on `balanced`, aside from the deprecated `priority ≥ 150` alias for `fallback: true` during transition). On non-`balanced` presets (`strict-failover`, `direct:`, legacy), signed bounded tie-breaker: `clamp(navPrioritySecPerStep·target.priority, 0, cap) − clamp(navWeightSecScale·targetWeightBias(weight), −cap, cap)`, with `cap = 0.5 s`. |
| `CacheSavingSec` | `cacheSavingSec` | Signed, non-positive (a saving): `−navCacheLaneSec · CacheGravity(c)`, `navCacheLaneSec = 20`. Applies only when the warm session's `(plan, model, protocol, credential)` matches the lane and the cache has not expired. A `ToolLoop` on its warm lane adds `−navToolLoopPinSec (60)` independently of prompt-cache capability, so mid-loop continuity is not broken by ordinary congestion or a provider without cache support. A demoted lane or one in a severe incident (`ErrorEWMA ≥ 0.40`) forfeits both the cache gravity and the tool-loop pin so healthy siblings take over. |
| `TierGuardSec` | `tierGuardSec` | Preserves the legacy demand-tier contract in seconds: `+25 s` for an under-tier lane, `+4 s` for an over-provisioned lane, `0` for an exact-tier match. |
| `ReservationSec` | `reservationSec` | Economy-only. Signed, non-positive: `−0.5 · max(0, BaseETASec − minBaseETA)` across eligible lanes: a background request is rewarded for choosing a slower lane, which keeps fast lanes clear for interactive foreground traffic. |
| `TotalCostSec` | `totalCostSec` | Signed sum of `etaWeight·BaseETASec` plus all other components (each already carries its sign; see the `gateway.md` formula). Ranking is ascending (`lower is better`). |

`BaseETASec` is scaled by `etaWeight` before summing: `1.0` under `fastest`, `0.4` under `economy` (see below).

## 3. Navigation profiles

`NavProfile(urgency)` maps request urgency onto one of two built-in profiles:

| Profile | Trigger | Behaviour |
|---|---|---|
| `fastest` | foreground (default) | Full ETA weight (`etaWeight = 1`), log shadow price `K+ = 4, cap+ = 12 s`, `K− = 1, cap− = 4 s`, no reservation discount. Minimizes `TotalCostSec`, steering fresh traffic to the clearest, lowest-ETA lane. |
| `economy` | `:background` model suffix or `X-Crabbro-Urgency: background` | Compressed ETA weight (`etaWeight = 0.4`), amplified log shadow price `K+ = 6, cap+ = 18 s`, `K− = 4, cap− = 18 s`, plus the negative `ReservationSec` discount for slower-than-fastest lanes. Background tasks soak up slower, underutilized, or expiring-quota capacity while fast lanes stay clear. |

The economy profile does not bypass candidate eligibility (cooldowns, hard quota, concurrency limits) — it only changes the pricing of the surviving lanes.

## 4. Congestion levels

Each candidate's live state is classified into one of four labels (`congestion`), exposed in both `gateway why` (`navCost.congestion`) and `gateway plans` (`nav[].congestion`):

| Label | Meaning | Rule |
|---|---|---|
| `clear` | lane is idle and healthy | `load < 0.40` and `ErrorEWMA < 0.15`, not demoted |
| `moderate` | noticeable queueing or soft errors | `0.40 ≤ load < 0.85` or `0.15 ≤ ErrorEWMA < 0.40` |
| `congested` | lane is near/over capacity, failing, or demoted | `load ≥ 0.85`, `ErrorEWMA ≥ 0.40`, or `demoted` |
| `blocked` | lane is not routable right now | plan/key/model cooling, disabled credential/key, or plan disabled. Rejected in Stage 3; not ranked and carries no `navCost` in the route decision. |

`gateway plans` computes these per model lane from route-independent state (plan concurrency, model EWMA, plan/key/model cooldowns, plan-level quota pace), so the snapshot reflects live load without needing a request preview.

## 5. Strict 5-band partition, soft windows & reserve hygiene

On **`balanced` routes** (with a non-`count_tokens` operation), `Router.Select` separates orthogonal declarative facts from dynamic cost pricing:

- `plan.billing` declares economic class (`IsMetered()`).
- `targets[].fallback` (`bool`, default `false`) declares off-contract or cross-family fallback membership (**orthogonal to `IsMetered()`**). During transition, deprecated `target.priority ≥ 150` without `fallback: true` emits a non-fatal deprecation warning and acts as an alias for `fallback: true`.
- `plan.limits.windows` (`mode: hard | soft`) and `limits.reservePct` declare capacity and reservation floors.
- `route.priority` (lower = more important) declares cross-route importance (for example, `decision` < `advisor` / `review-*` < `bulk` / `worker`).

Eligible candidates are partitioned into five strict ordered bands before comparing `TotalCostSec` (never gated on dynamic `rho`, avoiding turn-to-turn flips and hot-cache breaks):

| Band | Name (`navCost.band`) | Predicate |
|---|---|---|
| 0 | `primary` | `!metered && !fallback && !softExhausted && !reserveGuarded` |
| 1 | `reserved` | `!metered && !fallback && !softExhausted && reserveGuarded` (`reservedOverflow \|\| reserveUnknown`) |
| 2 | `soft_exhausted` | `!metered && !fallback && softExhausted` |
| 3 | `fallback` | `!metered && fallback` |
| 4 | `metered` | `metered` (sub-ordered `!fallback < fallback`, then `!softExhausted < softExhausted`) |

Within each band (and sub-group of Band 4), candidates sort ascending by `TotalCostSec` (tie-breakers: legacy `Scores.Total` descending, plan ID, model).

### Stage 3 hard levees & soft-window Band 2 semantics

Stage 3 hard rejections remain strictly physical or contractual: disabled target/plan, auth/token scope, capability/context window, cooldown, concurrency limit, provider-reported exhaustion (`100%`), and local `mode: hard` window exhaustion.

On `balanced` routes (non-`count_tokens`), **local `mode: soft` window exhaustion is not rejected in Stage 3**. Instead, the candidate is marked `SoftExhausted = true` and admitted into Band 2 (`soft_exhausted`). This guarantees that enabled fallback (Band 3) or metered (Band 4) targets can never bypass soft-exhausted flat-rate pools via `len(eligible) > 0`. The legacy Pass 2 soft-window fallback runs only for non-`balanced` presets and `count_tokens`.

### Cross-route reserve hygiene

A target's trunk-reservation floor `R` is resolved as: explicit `target.minRemainingPct`, else `plan.limits.reservePct` (default `25%` when shared with a strictly higher-priority enabled route), else `0`.

- `higherPriorityPlans` ignores `tgt.fallback` (and the deprecated `priority ≥ 150` alias) as well as `plan.billing.IsMetered()` plans so fallback and metered targets never claim reserves on shared pools.
- When `R > 0`, a window at or below `R` sets `reservedOverflow = true` (Band 1) and computes effective pace headroom `r_eff = max(r, 0.001)` inside Band 1 (or `r_eff = (r − R) / (1 − R)` above `R`).
- When `R > 0` and quota headroom is unobserved or stale (`len(windows) == 0` or stale remote snapshot) with no confirmed exhaustion or overflow, `reserveUnknown = true` demotes the candidate to Band 1 (`reserved`) rather than hard-rejecting it (avoiding full-pool deadlock) or letting it claim Band 0 primary priority blind. `QuotaTollSec` is clamped to `≥ 0` (rebates suppressed) while any known local braking toll is preserved, and `reservedOverflow` stays `false` so confirmed reserve breaches are never conflated with unknown headroom.

### Notes

- `QueueSec` uses `HealthStore.InFlight(plan.ID)`. The executor calls `AcquireInFlight` before the upstream attempt and `ReleaseInFlight` after it, so concurrent requests observe each other's load. A plan with no `limits.concurrency` uses `navDefaultLane = 8`.
- `target.priority` and `target.weight` are deprecated and inert on `balanced` routes (`PriorityBiasSec = 0`, legacy `Scores.Priority = 0`, `Scores.Weight = 0`). Non-fatal deprecation warnings are emitted by route validation without blocking loads or commits. Keep `target.priority` only for `strict-failover`, `direct:`, and legacy presets.
- `count_tokens` and non-`balanced` presets keep legacy ranking, and `count_tokens` candidates carry no `navCost`.

## 6. Explainability surfaces

### 6.1 `gateway why` and `gateway preview`

`RouteDecision.Candidates[].navCost` is a `NavCostBreakdown` (optional, omitted for rejected candidates and `count_tokens`). On `balanced` routes, `band` carries the candidate's band (`primary`, `reserved`, `soft_exhausted`, `fallback`, or `metered`), and `softExhausted` is set when admitted via a soft-exhausted local window. The CLI prints one line per eligible candidate:

```
candidate=zcode/glm-4.7 eligible=true quality=... total=...
  nav profile=fastest congestion=clear eta=5.4s queue=0.0s quota_toll=-1.0s incident=0.0s cache=0.0s tier_guard=0.0s total_cost=4.4s band=primary
```

The core numeric wire fields (`profile`, `congestion`, `baseEtaSec`, `queueSec`, `quotaTollSec`, `incidentSec`, `crossProtocolSec`, `priorityBiasSec`, `cacheSavingSec`, `tierGuardSec`, `reservationSec`, `totalCostSec`) are always serialized so consumers do not branch on absent zeroes; `band`, `paceRatio`, `reservePct`, `reservedOverflow`, and `softExhausted` use `omitempty`.

### 6.2 `gateway plans`

Each `GatewayPlanStatus` gains an optional `nav` array of per-model lanes:

```json
"nav": [
  { "model": "glm-4.7", "congestion": "moderate", "inFlight": 3, "laneConcurrency": 8,
    "baseEtaSec": 5.4, "queueSec": 1.69, "quotaTollSec": 0, "incidentSec": 0, "totalCostSec": 7.09 }
]
```

`inFlight` is omitted when zero, so the block stays compact for an idle gateway. `gateway plans --pretty` renders a `nav <model> congestion=<level> eta=… queue=… toll=… incident=… total=…` line per lane.

## 7. Design principles & orthogonal boundaries

1. **Objective throughput measurement, never overthinking heuristics.** The gateway measures physical token emission rate (`(output_tokens + reasoning_tokens) / gen_ms`) and TTFT objectively, with a 30-minute EWMA half-life so stable fast lanes are not forgotten between waves (while transient error EWMA decays on a shorter 5-minute half-life). `crabbro` never guesses or penalizes whether a model is "overthinking" — reasoning depth is controlled by caller-supplied `effort` / `thinking` budgets preserved faithfully across `GenIR` translation, not by gateway heuristics.
2. **Smooth cost degradation instead of hard circuit breakers.** Congestion, slow throughput, and transient incidents raise `TotalCostSec` continuously and decay automatically without permanently tripping lanes offline.
3. **Foreground vs. background lane separation.** Latency-insensitive workloads declare `:background` or `X-Crabbro-Urgency: background` (`economy` profile) to absorb slower or underutilized quota windows while preserving low-ETA lanes for interactive foreground work.
