import { derived, unwrap, type MaybeSignal } from "meowjsx/signal";
import { Icon } from "../workbench-icons";
import {
  emptyAnswer,
  primaryQuotaWindow,
  quotaWindowStatus,
  type Freshness,
  type GatewayCallbacks,
  type GatewaySnapshot,
  type KeyState,
  type PlanState,
  type PlanView,
  type RouteView,
  type UsageBucketView,
  type UsageWindow,
} from "../../gateway-contract";
import { usageWindow } from "../../gateway-store";
import { PlanIcon } from "./plan-icon";
import { cacheHitRate } from "./usage-model";
import { MetricToggle, UsageTrendChart, resetTrendInspection } from "./usage-trend";

const usageWindows: readonly UsageWindow[] = ["1h", "24h", "7d"];
const count = new Intl.NumberFormat();
const compact = new Intl.NumberFormat(undefined, { notation: "compact", maximumFractionDigits: 1 });
const percent = new Intl.NumberFormat(undefined, { style: "percent", maximumFractionDigits: 1 });

const MAX_OVERVIEW_PLANS = 5;
const MAX_OVERVIEW_ROUTES = 4;

const planLabels: Record<PlanState, string> = {
  disabled: "Disabled",
  missingCredential: "Missing credential",
  ready: "Ready",
  unhealthy: "Unhealthy",
  cooling: "Cooling",
  cooldownEnded: "Cooldown ended",
};

const keyLabels: Record<KeyState, string> = {
  disabled: "Disabled",
  missing: "Missing",
  unhealthy: "Unhealthy",
  cooling: "Cooling",
  modelCooling: "Model cooling",
  ready: "Ready",
};

function StaleNote({ freshness }: { freshness: Freshness }) {
  return freshness === "stale" ? (
    <p class="gw-stale-note">Last successful answer · latest refresh failed</p>
  ) : null;
}

function planTone(state: PlanState): "ok" | "bad" | "muted" {
  if (state === "ready" || state === "cooldownEnded") return "ok";
  if (state === "unhealthy" || state === "missingCredential" || state === "cooling") return "bad";
  return "muted";
}

function planNeedsAttention(plan: PlanView): boolean {
  return (
    plan.state === "unhealthy" ||
    plan.state === "missingCredential" ||
    plan.state === "cooling" ||
    plan.quotaFreshness === "stale" ||
    Boolean(plan.lastQuotaError) ||
    Boolean(plan.resetListError) ||
    (plan.reminders?.length ?? 0) > 0 ||
    Boolean(plan.keyState && plan.keyState.state !== "ready") ||
    plan.quotaWindows.some(quotaWindow => {
      const status = quotaWindowStatus(plan, quotaWindow);
      return status.kind === "exhausted" || (status.kind === "known" && (quotaWindow.state === "critical" || quotaWindow.state === "warn"));
    })
  );
}

/** Lower score sorts first so degraded, erroring, and warned plans stay visible at the top. */
function planAttentionRank(plan: PlanView): number {
  if (plan.state === "unhealthy" || plan.state === "missingCredential") return 0;
  if (plan.state === "cooling") return 1;
  if (plan.lastQuotaError || plan.resetListError) return 2;
  if (plan.quotaFreshness === "stale") return 3;
  const hasCriticalOrExhausted = plan.quotaWindows.some(quotaWindow => {
    const status = quotaWindowStatus(plan, quotaWindow);
    return status.kind === "exhausted" || (status.kind === "known" && quotaWindow.state === "critical");
  });
  if (hasCriticalOrExhausted) return 4;
  if (plan.keyState && plan.keyState.state !== "ready") return 5;
  const hasWarn = plan.quotaWindows.some(quotaWindow => {
    const status = quotaWindowStatus(plan, quotaWindow);
    return status.kind === "known" && quotaWindow.state === "warn";
  });
  if (hasWarn || (plan.reminders?.length ?? 0) > 0) return 6;
  if (plan.state === "ready" || plan.state === "cooldownEnded") return 7;
  return 8;
}

function summarizePlanDetail(plan: PlanView): { text: string; isError: boolean } {
  const primary = primaryQuotaWindow(plan);
  if (plan.lastQuotaError) {
    return { text: plan.lastQuotaError, isError: true };
  }
  if (plan.resetListError) {
    return { text: `Reset list error: ${plan.resetListError}`, isError: true };
  }
  const reminderCount = plan.reminders?.length ?? 0;
  const reminderSuffix = reminderCount > 0
    ? ` · ${reminderCount} quota ${reminderCount === 1 ? "reminder" : "reminders"}`
    : "";
  if (plan.quotaFreshness === "stale") {
    return primary.quotaWindow
      ? { text: `${primary.quotaWindow.name} · ${primary.status.label} · Provider quota is stale${reminderSuffix}`, isError: true }
      : { text: `Provider quota is stale${reminderSuffix}`, isError: true };
  }
  if (plan.keyState && plan.keyState.state !== "ready") {
    return {
      text: `Key ${plan.keyState.id} · ${keyLabels[plan.keyState.state]}${reminderSuffix}`,
      isError: plan.keyState.state === "unhealthy" || plan.keyState.state === "missing",
    };
  }
  if (primary.quotaWindow) {
    return {
      text: `${primary.quotaWindow.name} · ${primary.status.label}${reminderSuffix}`,
      isError: primary.status.kind === "exhausted" || primary.quotaWindow.state === "critical",
    };
  }
  if (plan.quotaWindows.length === 0 && plan.quotaBalance) {
    return {
      text: `Balance · ${plan.quotaBalance}${reminderSuffix}`,
      isError: false,
    };
  }
  const notedWindow = plan.quotaWindows.find(w => Boolean(w.note));
  if (notedWindow?.note) {
    return {
      text: `${notedWindow.name} · ${notedWindow.note}${reminderSuffix}`,
      isError: false,
    };
  }
  if (plan.quotaWindows.length > 0) {
    return {
      text: `${plan.quotaWindows.length} quota ${plan.quotaWindows.length === 1 ? "window" : "windows"} · Unknown${reminderSuffix}`,
      isError: false,
    };
  }
  if (plan.billingSummary) {
    return { text: `${plan.billingSummary}${reminderSuffix}`, isError: false };
  }
  if (plan.description) {
    return { text: `${plan.description}${reminderSuffix}`, isError: false };
  }
  return { text: `No quota windows reported${reminderSuffix}`, isError: false };
}

function summarizeRouteDetail(route: RouteView): string {
  const parts: string[] = [route.family || "Any family", `Priority ${route.priority}`];
  const targets = route.targets ?? [];
  if (targets.length > 0) {
    const enabledCount = targets.filter(t => t.enabled).length;
    parts.push(`${enabledCount}/${targets.length} targets`);
  } else {
    parts.push("0 targets");
  }
  if (route.fallback) parts.push("Fallback");
  return parts.join(" · ");
}

function buildAttentionSummary(data: GatewaySnapshot, plans: readonly PlanView[]): string {
  const staleParts: string[] = [];
  if (data.statusFreshness === "stale") staleParts.push("status");
  if (data.plansFreshness === "stale") staleParts.push("plans");
  if (data.routesFreshness === "stale") staleParts.push("routes");
  if (data.usageFreshness === "stale") staleParts.push("usage");

  const flaggedPlans = plans.filter(planNeedsAttention);
  const guardCount = data.resetGuardsFreshness === "fresh" ? (data.resetGuards?.length ?? 0) : 0;
  const parts: string[] = [];
  if (data.statusFreshness !== "unknown" && data.status.enabled && flaggedPlans.length > 0) {
    parts.push(`${flaggedPlans.length} ${flaggedPlans.length === 1 ? "plan needs" : "plans need"} attention`);
  }
  if (guardCount > 0) {
    parts.push(`${guardCount} reset ${guardCount === 1 ? "guard" : "guards"}`);
  }
  if (staleParts.length > 0) {
    parts.push(`stale ${staleParts.join(", ")}`);
  }
  return parts.join(" · ");
}

function formatOverviewCacheHit(totals: UsageBucketView): string {
  if (typeof totals.cacheReadTokens === "number") {
    const ratio = cacheHitRate(totals.inputTokens, totals.cacheReadTokens);
    return ratio === null ? "—" : percent.format(ratio);
  }
  if (
    totals.totalTokens > 0 &&
    typeof totals.cacheHitRatio === "number" &&
    Number.isFinite(totals.cacheHitRatio) &&
    totals.cacheHitRatio >= 0
  ) {
    return percent.format(totals.cacheHitRatio);
  }
  return "—";
}

function selectOverviewPlans(plans: readonly PlanView[]): {
  visible: readonly PlanView[];
  hiddenCount: number;
} {
  const sorted = [...plans].sort((a, b) => planAttentionRank(a) - planAttentionRank(b));
  const attentionCount = sorted.filter(planNeedsAttention).length;
  const limit = Math.max(MAX_OVERVIEW_PLANS, Math.min(attentionCount, 6));
  const visible = sorted.slice(0, limit);
  return { visible, hiddenCount: Math.max(0, sorted.length - visible.length) };
}

function selectOverviewRoutes(routes: readonly RouteView[]): {
  visible: readonly RouteView[];
  hiddenCount: number;
} {
  const sorted = [...routes].sort((a, b) => {
    if (a.enabled !== b.enabled) return a.enabled ? -1 : 1;
    return a.priority - b.priority;
  });
  const visible = sorted.slice(0, MAX_OVERVIEW_ROUTES);
  return { visible, hiddenCount: Math.max(0, sorted.length - visible.length) };
}

export function GatewayOverview({
  data: dataInput,
  actions,
  busy: busyInput,
}: {
  data: MaybeSignal<GatewaySnapshot>;
  actions: GatewayCallbacks;
  busy: MaybeSignal<boolean>;
}) {
  const dataSig = derived(() => unwrap(dataInput));
  const busySig = derived(() => unwrap(busyInput));

  return (
    <div class="gw-overview">
      {derived(() => {
        const data = dataSig.value;
        const plans = data.plansFreshness === "unknown" ? [] : (data.plans ?? []);
        const statusKnown = data.statusFreshness !== "unknown";
        const statusTone = !statusKnown ? "muted" : data.status.enabled ? "ok" : "muted";
        const attention = buildAttentionSummary(data, plans);
        return (
          <section class="gw-card gw-hero" aria-label="Gateway serving status">
            <div class="gw-hero-status">
              <div class="gw-status-line">
                <span class={`gw-dot is-${statusTone}`} aria-hidden="true" />
                <h2 class="gw-heading">
                  {!statusKnown
                    ? "Gateway status unknown"
                    : data.status.enabled
                      ? "Serving"
                      : "Disabled"}
                </h2>
                {statusKnown && data.status.listenAddr ? (
                  <code class="gw-listen">{data.status.listenAddr}</code>
                ) : null}
              </div>
              {!statusKnown ? (
                <p class="gw-subline">{emptyAnswer("Gateway status", "unknown")}</p>
              ) : (
                <p class="gw-subline">
                  {data.status.enabled
                    ? `${data.status.healthyPlans} of ${data.status.planCount} plans healthy · ${data.status.routeCount} ${data.status.routeCount === 1 ? "route" : "routes"}`
                    : "Gateway listener is stopped"}
                  {attention ? (
                    <>
                      {" · "}
                      <span class="gw-attention">{attention}</span>
                    </>
                  ) : null}
                </p>
              )}
              <StaleNote freshness={data.statusFreshness} />
            </div>

            <div class="gw-hero-actions">
              <button
                type="button"
                class="gw-btn gw-btn-primary"
                disabled={derived(() => busySig.value || data.statusFreshness !== "fresh")}
                onClick={() => {
                  void actions.onAction(data.status.enabled ? "stop" : "start", undefined);
                }}
              >
                <Icon name={data.status.enabled ? "stop" : "play"} />
                <span>{data.status.enabled ? "Stop gateway" : "Start gateway"}</span>
              </button>
              <button
                type="button"
                class="gw-btn"
                disabled={derived(() => busySig.value || data.statusFreshness !== "fresh" || !data.status.enabled)}
                onClick={() => {
                  void actions.onAction("reload", undefined);
                }}
              >
                <Icon name="replay" />
                <span>Reload configuration</span>
              </button>
            </div>
          </section>
        );
      })}

      <div class="gw-overview-grid">
        <section class="gw-card gw-traffic-panel" aria-label="Traffic summary">
          <div class="gw-section-bar gw-traffic-bar">
            <div class="gw-section-title-group">
              <span class="gw-section-label">Traffic</span>
            </div>
            <div class="gw-traffic-controls">
              <MetricToggle />
              <div class="gw-usage-windows" role="group" aria-label="Usage window">
                {usageWindows.map(range => (
                  <button
                    type="button"
                    class={derived(() => `gw-usage-window${usageWindow.value === range ? " is-selected" : ""}`)}
                    aria-pressed={derived(() => (usageWindow.value === range ? "true" : "false"))}
                    disabled={busySig}
                    key={range}
                    onClick={() => {
                      if (range === usageWindow.value) return;
                      resetTrendInspection();
                      usageWindow.value = range;
                      void actions.onRefresh();
                    }}
                  >
                    {range}
                  </button>
                ))}
              </div>
              <button
                type="button"
                class="gw-link-btn"
                onClick={() => actions.onSelect("usage")}
              >
                <span>View usage</span>
                <Icon name="chevron-right" />
              </button>
            </div>
          </div>

          {derived(() => {
            const data = dataSig.value;
            const selected = usageWindow.value;
            const usageKnown = data.usageFreshness !== "unknown" && Boolean(data.usage.window);
            const windowMismatch = usageKnown && data.usage.window !== selected;
            if (!windowMismatch && data.usageFreshness !== "stale") return null;
            return (
              <div class="gw-traffic-notices">
                {windowMismatch ? (
                  <p class="gw-usage-notice" role="status">
                    Loading {selected} · showing the confirmed {data.usage.window} answer
                  </p>
                ) : null}
                {data.usageFreshness === "stale" ? (
                  <p class="gw-stale-note">Last successful answer · latest refresh failed</p>
                ) : null}
              </div>
            );
          })}

          {derived(() => {
            const data = dataSig.value;
            const gatewayOff = data.statusFreshness === "fresh" && !data.status.enabled;
            const usageKnown = data.usageFreshness !== "unknown" && Boolean(data.usage.window);
            const totals = data.usage.totals;
            return usageKnown ? (
              <>
                <UsageTrendChart
                  window={data.usage.window}
                  trend={data.usage.trend}
                  usageFreshness={data.usageFreshness}
                />

                <dl class="gw-metrics-row gw-overview-metrics">
                  <div class="gw-metric-cell">
                    <dt>Requests</dt>
                    <dd>{count.format(totals.requests)}</dd>
                  </div>
                  <div class="gw-metric-cell">
                    <dt>Retries</dt>
                    <dd>{count.format(totals.retries ?? 0)}</dd>
                  </div>
                  <div class="gw-metric-cell">
                    <dt>Errors</dt>
                    <dd class={totals.errors > 0 ? "is-error" : undefined}>{count.format(totals.errors)}</dd>
                  </div>
                  <div class="gw-metric-cell gw-metric-cell-tokens">
                    <dt>Tokens</dt>
                    <dd>
                      <span>{count.format(totals.totalTokens)}</span>
                      {totals.inputTokens > 0 || totals.outputTokens > 0 ? (
                        <span class="gw-metric-sub">
                          {`${compact.format(totals.inputTokens)}\u00A0in · ${compact.format(totals.outputTokens)}\u00A0out`}
                        </span>
                      ) : null}
                    </dd>
                  </div>
                  <div class="gw-metric-cell">
                    <dt>Cache hit rate</dt>
                    <dd>{formatOverviewCacheHit(totals)}</dd>
                  </div>
                </dl>
              </>
            ) : (
              <div class="gw-traffic-empty">
                <p class="gw-empty">{emptyAnswer("Usage", data.usageFreshness, gatewayOff)}</p>
              </div>
            );
          })}
        </section>

        {derived(() => {
          const data = dataSig.value;
          const plans = data.plansFreshness === "unknown" ? [] : (data.plans ?? []);
          const routes = data.routesFreshness === "unknown" ? [] : (data.routes ?? []);
          const gatewayOff = data.statusFreshness === "fresh" && !data.status.enabled;
          const enabledRoutesCount = routes.filter(r => r.enabled).length;
          const { visible: visiblePlans, hiddenCount: hiddenPlanCount } = selectOverviewPlans(plans);
          const { visible: visibleRoutes, hiddenCount: hiddenRouteCount } = selectOverviewRoutes(routes);
          return (
            <aside class="gw-runtime-rail" aria-label="Plans and routes status">
              <section class="gw-pane" aria-label="Plan health overview">
                <div class="gw-pane-head">
                  <div class="gw-pane-title-wrap">
                    <h3 class="gw-heading">Plan Health</h3>
                    {data.statusFreshness !== "unknown" && plans.length > 0 ? (
                      <span class="gw-pane-meta">
                        {data.status.healthyPlans}/{data.status.planCount} healthy
                      </span>
                    ) : null}
                  </div>
                  <button
                    type="button"
                    class="gw-link-btn"
                    onClick={() => actions.onSelect("plans")}
                  >
                    <span>Plans &amp; Quotas</span>
                    <Icon name="chevron-right" />
                  </button>
                </div>
                {data.plansFreshness === "stale" ? (
                  <div class="gw-pane-stale">
                    <StaleNote freshness={data.plansFreshness} />
                  </div>
                ) : null}
                {plans.length === 0 ? (
                  <p class="gw-empty">
                    {emptyAnswer("Plans", data.plansFreshness, gatewayOff, "~/.crabbro/gateway/plans/")}
                  </p>
                ) : (
                  <div class="gw-list">
                    {visiblePlans.map(plan => {
                      const detail = summarizePlanDetail(plan);
                      const tone = planTone(plan.state);
                      const flagged = planNeedsAttention(plan);
                      return (
                        <div class={`gw-row${flagged ? " is-attention" : ""}`} key={plan.id}>
                          <div class="gw-row-main">
                            <span class="gw-row-name gw-row-plan-name">
                              <PlanIcon plan={plan} size={15} className="gw-overview-plan-icon" />
                              <span>{plan.name}</span>
                            </span>
                            <span class={`gw-row-detail${detail.isError ? " is-error" : ""}`}>
                              {detail.text}
                            </span>
                          </div>
                          <span class={`gw-state${tone === "bad" ? " is-bad" : ""}`}>
                            <span class={`gw-dot is-${tone}`} aria-hidden="true" />
                            <span>{planLabels[plan.state]}</span>
                          </span>
                        </div>
                      );
                    })}
                    {hiddenPlanCount > 0 ? (
                      <button
                        type="button"
                        class="gw-more-row"
                        onClick={() => actions.onSelect("plans")}
                      >
                        <span>
                          +{hiddenPlanCount} more {hiddenPlanCount === 1 ? "plan" : "plans"}
                        </span>
                        <Icon name="chevron-right" />
                      </button>
                    ) : null}
                  </div>
                )}
              </section>

              <section class="gw-pane" aria-label="Routes overview">
                <div class="gw-pane-head">
                  <div class="gw-pane-title-wrap">
                    <h3 class="gw-heading">
                      <button
                        type="button"
                        class="gw-pane-title-link"
                        onClick={() => actions.onSelect("routes")}
                      >
                        <span>Routes</span>
                        <Icon name="chevron-right" />
                      </button>
                    </h3>
                    {routes.length > 0 ? (
                      <span class="gw-pane-meta">
                        {enabledRoutesCount}/{routes.length} enabled
                      </span>
                    ) : null}
                  </div>
                </div>
                {data.routesFreshness === "stale" ? (
                  <div class="gw-pane-stale">
                    <StaleNote freshness={data.routesFreshness} />
                  </div>
                ) : null}
                {routes.length === 0 ? (
                  <p class="gw-empty">
                    {emptyAnswer("Routes", data.routesFreshness, gatewayOff, "~/.crabbro/gateway/routes/")}
                  </p>
                ) : (
                  <div class="gw-list">
                    {visibleRoutes.map(route => (
                      <div class="gw-row" key={route.id}>
                        <div class="gw-row-main">
                          <span class="gw-row-name">{route.name}</span>
                          <span class="gw-row-detail">{summarizeRouteDetail(route)}</span>
                        </div>
                        <span class="gw-state">
                          <span
                            class={`gw-dot is-${route.enabled ? "ok" : "muted"}`}
                            aria-hidden="true"
                          />
                          <span>{route.enabled ? "Enabled" : "Disabled"}</span>
                        </span>
                      </div>
                    ))}
                    {hiddenRouteCount > 0 ? (
                      <button
                        type="button"
                        class="gw-more-row"
                        onClick={() => actions.onSelect("routes")}
                      >
                        <span>
                          +{hiddenRouteCount} more {hiddenRouteCount === 1 ? "route" : "routes"}
                        </span>
                        <Icon name="chevron-right" />
                      </button>
                    ) : null}
                  </div>
                )}
              </section>
            </aside>
          );
        })}
      </div>
    </div>
  );
}
