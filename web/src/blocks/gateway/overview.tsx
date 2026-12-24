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
} from "../../gateway-contract";

const count = new Intl.NumberFormat();
const compact = new Intl.NumberFormat(undefined, { notation: "compact", maximumFractionDigits: 1 });
const percent = new Intl.NumberFormat(undefined, { style: "percent", maximumFractionDigits: 1 });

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

export function GatewayOverview({
  data,
  actions,
  busy,
}: {
  data: GatewaySnapshot;
  actions: GatewayCallbacks;
  busy: boolean;
}) {
  const plans = data.plansFreshness === "unknown" ? [] : (data.plans ?? []);
  const routes = data.routesFreshness === "unknown" ? [] : (data.routes ?? []);
  const gatewayOff = data.statusFreshness === "fresh" && !data.status.enabled;
  const statusKnown = data.statusFreshness !== "unknown";
  const usageKnown = data.usageFreshness !== "unknown" && Boolean(data.usage.window);
  const statusTone = !statusKnown ? "muted" : data.status.enabled ? "ok" : "muted";
  const attention = buildAttentionSummary(data, plans);
  const totals = data.usage.totals;
  const enabledRoutesCount = routes.filter(r => r.enabled).length;

  return (
    <div class="gw-overview">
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
            disabled={busy || data.statusFreshness !== "fresh"}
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
            disabled={busy || data.statusFreshness !== "fresh" || !data.status.enabled}
            onClick={() => {
              void actions.onAction("reload", undefined);
            }}
          >
            <Icon name="replay" />
            <span>Reload configuration</span>
          </button>
        </div>
      </section>

      <section class="gw-card" aria-label="Traffic summary">
        <div class="gw-section-bar">
          <div class="gw-section-title-group">
            <span class="gw-section-label">Traffic</span>
            {usageKnown ? <span class="gw-pill">{data.usage.window}</span> : null}
            {data.usageFreshness === "stale" ? (
              <span class="gw-stale-note">Last successful answer</span>
            ) : null}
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

        {usageKnown ? (
          <dl class="gw-metrics-row">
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
            <div class="gw-metric-cell">
              <dt>Tokens</dt>
              <dd>
                <span>{count.format(totals.totalTokens)}</span>
                {totals.inputTokens > 0 || totals.outputTokens > 0 ? (
                  <span class="gw-metric-sub">
                    {compact.format(totals.inputTokens)} in · {compact.format(totals.outputTokens)} out
                  </span>
                ) : null}
              </dd>
            </div>
            <div class="gw-metric-cell">
              <dt>Cache hit rate</dt>
              <dd>{totals.totalTokens > 0 ? percent.format(totals.cacheHitRatio ?? 0) : "—"}</dd>
            </div>
          </dl>
        ) : (
          <p class="gw-empty">{emptyAnswer("Usage", data.usageFreshness, gatewayOff)}</p>
        )}
      </section>

      <div class="gw-split">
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
              {plans.map(plan => {
                const detail = summarizePlanDetail(plan);
                const tone = planTone(plan.state);
                return (
                  <div class="gw-row" key={plan.id}>
                    <div class="gw-row-main">
                      <span class="gw-row-name">{plan.name}</span>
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
            </div>
          )}
        </section>

        <section class="gw-pane" aria-label="Routes overview">
          <div class="gw-pane-head">
            <div class="gw-pane-title-wrap">
              <h3 class="gw-heading">Routes</h3>
              {routes.length > 0 ? (
                <span class="gw-pane-meta">
                  {enabledRoutesCount}/{routes.length} enabled
                </span>
              ) : null}
            </div>
            <button
              type="button"
              class="gw-link-btn"
              onClick={() => actions.onSelect("routes")}
            >
              <span>Routes</span>
              <Icon name="chevron-right" />
            </button>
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
              {routes.map(route => (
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
            </div>
          )}
        </section>
      </div>
    </div>
  );
}
