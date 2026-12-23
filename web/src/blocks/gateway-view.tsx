import { Icon } from "./workbench-icons";
import { mapSignal, signal } from "meowjsx/signal";
import { WorkbenchPanel } from "./workbench-panel";
import {
  emptyAnswer, gatewaySections, type Freshness, type GatewayCallbacks, type GatewaySnapshot,
  type KeyState, type PlanState, type UsageBucketView, type UsageWindow,
} from "../gateway-contract";
import { gatewayBusy, gatewayFeedback, gatewayLoading, gatewaySnapshot, usageWindow } from "../gateway-store";
import { gatewaySection } from "../navigation";

const planLabels: Record<PlanState, string> = {
  disabled: "Disabled", missingCredential: "Missing credential", ready: "Ready",
  unhealthy: "Unhealthy", cooling: "Cooling", cooldownEnded: "Cooldown ended",
};
const keyLabels: Record<KeyState, string> = {
  disabled: "Disabled", missing: "Missing", unhealthy: "Unhealthy", cooling: "Cooling",
  modelCooling: "Model cooling", ready: "Ready",
};
const windows: readonly UsageWindow[] = ["1h", "24h", "7d"];
const expandedRoute = signal("");
const count = new Intl.NumberFormat();
const percent = new Intl.NumberFormat(undefined, { style: "percent", maximumFractionDigits: 1 });

function FreshnessNote({ freshness }: { freshness: Freshness }) {
  return freshness === "stale" ? <p class="gateway-stale">Last successful answer · latest refresh failed</p> : null;
}

function Overview({ data, actions, busy }: { data: GatewaySnapshot; actions: GatewayCallbacks; busy: boolean }) {
  return <div class="grid gateway-overview">
    <WorkbenchPanel title="Gateway status">
        <FreshnessNote freshness={data.statusFreshness}/>
        {data.statusFreshness === "unknown" ? <p>{emptyAnswer("Gateway status", "unknown")}</p> : <>
          <strong>{data.status.enabled ? "Enabled" : "Disabled"}</strong>
          {data.status.listenAddr && <p>{data.status.listenAddr}</p>}
          {data.status.enabled && <p>{data.status.healthyPlans} of {data.status.planCount} plans healthy · {data.status.routeCount} routes</p>}
        </>}
        <div class="gateway-actions">
          <button disabled={busy || data.statusFreshness !== "fresh"} onClick={() => {
            void actions.onAction(data.status.enabled ? "stop" : "start", undefined);
          }}><Icon name={data.status.enabled ? "stop" : "play"}/>{data.status.enabled ? "Stop gateway" : "Start gateway"}</button>
          <button disabled={busy || data.statusFreshness !== "fresh" || !data.status.enabled} onClick={() => {
            void actions.onAction("reload", undefined);
          }}><Icon name="replay"/>Reload configuration</button>
        </div>
      </WorkbenchPanel>
    <WorkbenchPanel title="Traffic">
        <FreshnessNote freshness={data.usageFreshness}/>
        {data.usage.window ? <><p>{data.usage.window}</p><UsageTotals totals={data.usage.totals}/></> :
          <p>{emptyAnswer("Usage", data.usageFreshness, data.statusFreshness === "fresh" && !data.status.enabled)}</p>}
        <button onClick={() => actions.onSelect("usage")}><Icon name="chart"/>View usage</button>
      </WorkbenchPanel>
  </div>;
}

function Plans({ data, actions, busy }: { data: GatewaySnapshot; actions: GatewayCallbacks; busy: boolean }) {
  const plans = data.plans ?? [];
  const gatewayOff = data.statusFreshness === "fresh" && !data.status.enabled;
  const disabled = busy || data.plansFreshness !== "fresh" || data.statusFreshness !== "fresh" || gatewayOff;
  return <>
    <div class="gateway-actions">
      <button disabled={disabled} onClick={() => { void actions.onAction("refreshQuotas", undefined); }}><Icon name="replay"/>Refresh quotas</button>
    </div>
    <FreshnessNote freshness={data.plansFreshness}/>
    {plans.length === 0 && <p>{emptyAnswer("Plans", data.plansFreshness, gatewayOff, "~/.crabbro/gateway/plans/")}</p>}
    <div class="grid gateway-plans">{plans.map(({ keyState, ...plan }) => <WorkbenchPanel title={plan.name}>
        <strong>{planLabels[plan.state]}</strong>
        {plan.description && <p class="muted">{plan.description}</p>}
        <p class="muted">Billing: {plan.billingSummary || "Unspecified"}
          {plan.billing?.expiresAt ? ` · ${new Date(plan.billing.expiresAt).getTime() > Date.now() ? "Expires" : "Expired"} ${new Date(plan.billing.expiresAt).toLocaleString()}` : ""}
        </p>
        <div class="gateway-actions">
          <button disabled={disabled} onClick={() => { void actions.onAction("resetPlanCooldown", { plan: plan.id }); }}><Icon name="undo"/>Reset plan cooldown</button>
        </div>
        {plan.quotaFreshness === "stale" && <p class="gateway-stale">Provider quota is stale</p>}
        {plan.lastQuotaError && <p>{plan.lastQuotaError}</p>}
        {plan.quotaWindows.length === 0 && <p>No quota windows reported.</p>}
        {plan.quotaWindows.map(window => <div class="quota-window" data-state={window.state}>
          <span>{window.name} · {window.source}</span>
          {window.remainingRatio === undefined ? <span>Remaining quota unavailable</span> : <>
            <meter min={0} max={1} low={0.15} high={0.35} optimum={1} value={Math.max(0, Math.min(1, window.remainingRatio))}
              aria-label={`${window.name} remaining quota`}/>
            <span>{percent.format(window.remainingRatio)} remaining</span>
          </>}
          {window.resetAt && <span>Resets {new Date(window.resetAt).toLocaleString()}</span>}
        </div>)}
        {[...new Set(plan.resetScopes ?? [])].map(scope => <button disabled={disabled || plan.quotaFreshness !== "fresh"} onClick={() => {
          if (window.confirm(`Redeem a quota reset for ${plan.name}${scope ? ` (${scope})` : ""}?`)) {
            void actions.onAction("resetQuota", { plan: plan.id, scope });
          }
        }}>Redeem quota reset{scope ? ` · ${scope}` : ""}</button>)}
        {keyState ? <div class="gateway-keys">
          <span>{keyState.id} · {keyLabels[keyState.state]}</span>
          <div class="gateway-actions">
            <button disabled={disabled} onClick={() => {
              void actions.onAction("setKeyDisabled", { plan: plan.id, key: keyState.id, disabled: keyState.state !== "disabled" });
            }}>{keyState.state === "disabled" ? "Enable key" : "Disable key"}</button>
            <button disabled={disabled} onClick={() => {
              void actions.onAction("resetKeyCooldown", { plan: plan.id, key: keyState.id });
            }}><Icon name="undo"/>Reset key cooldown</button>
          </div>
        </div> : null}
      </WorkbenchPanel>)}</div>
  </>;
}

function Routes({ data }: { data: GatewaySnapshot }) {
  const routes = data.routes ?? [];
  const gatewayOff = data.statusFreshness === "fresh" && !data.status.enabled;
  return <>
    <FreshnessNote freshness={data.routesFreshness}/>
    {routes.length === 0 && <p>{emptyAnswer("Routes", data.routesFreshness, gatewayOff, "~/.crabbro/gateway/routes/")}</p>}
    {mapSignal(expandedRoute, expanded => <div class="gateway-list">{routes.map(route => <WorkbenchPanel title={route.name}>
        <p>{route.family || "Any family"} · Priority {route.priority} · {route.enabled ? "Enabled" : "Disabled"}
          {route.fallback ? " · Fallback candidates configured" : ""}</p>
        <button type="button" aria-expanded={expanded === route.id ? "true" : "false"} onClick={() => {
          expandedRoute.value = expanded === route.id ? "" : route.id;
        }}><Icon name={expanded === route.id ? "chevron" : "chevron-right"}/>{expanded === route.id ? "Hide targets" : "Show targets"}</button>
        {expanded === route.id && <>
          {route.preset && <p>Routing policy {route.preset}</p>}
          {route.protocols?.length ? <p>Protocols {route.protocols.join(", ")}</p> : null}
          {route.targets?.length ? <ul>{route.targets.map(target => <li>
            {target.plan}/{target.model} · Priority {target.priority} · {target.enabled ? "Enabled" : "Disabled"}
            {target.endpointProtocol ? ` · ${target.endpointProtocol}` : ""}
            {target.whenTier?.length ? ` · ${target.whenTier.join(", ")}` : ""}
          </li>)}</ul> : <p>No targets reported.</p>}
        </>}
      </WorkbenchPanel>)}</div>)}
  </>;
}

function UsageTotals({ totals }: { totals: UsageBucketView }) {
  return <dl class="gateway-metrics">
    <div><dt>Requests</dt><dd>{count.format(totals.requests)}</dd></div>
    <div><dt>Retries</dt><dd>{count.format(totals.retries ?? 0)}</dd></div>
    <div><dt>Errors</dt><dd>{count.format(totals.errors)}</dd></div>
    <div><dt>Tokens</dt><dd>{count.format(totals.totalTokens)}</dd></div>
    <div><dt>Cache hit rate</dt><dd>{totals.totalTokens > 0 ? percent.format(totals.cacheHitRatio ?? 0) : "—"}</dd></div>
  </dl>;
}

function Usage({ data, actions, busy }: { data: GatewaySnapshot; actions: GatewayCallbacks; busy: boolean }) {
  const usage = data.usage;
  const buckets = usage.buckets ?? [];
  return mapSignal(usageWindow, selected => <>
    <div class="gateway-actions" aria-label="Usage window">
      {windows.map(range => <button type="button" aria-pressed={selected === range ? "true" : "false"} disabled={busy} onClick={() => {
        if (range === usageWindow.value) return;
        usageWindow.value = range;
        void actions.onRefresh();
      }}>{range}</button>)}
    </div>
    <FreshnessNote freshness={data.usageFreshness}/>
    {usage.window && usage.window !== selected && <p>Showing the {usage.window} answer · {selected} selected</p>}
    {usage.window && <UsageTotals totals={usage.totals}/>}
    {buckets.length === 0 ? <p>{emptyAnswer("Usage buckets", data.usageFreshness, data.statusFreshness === "fresh" && !data.status.enabled)}</p> :
      <table class="gateway-table">
        <caption>Usage by plan and model · {usage.window || "range unconfirmed"}</caption>
        <thead><tr><th scope="col">Plan</th><th scope="col">Model</th><th scope="col">Requests</th><th scope="col">Errors</th><th scope="col">Tokens</th></tr></thead>
        <tbody>{buckets.map(bucket => <tr><td>{bucket.plan}</td><td>{bucket.model}</td>
          <td>{count.format(bucket.requests)}</td><td>{count.format(bucket.errors)}</td><td>{count.format(bucket.totalTokens)}</td></tr>)}</tbody>
      </table>}
  </>);
}

const sectionIcons = { overview: "server", plans: "sliders", routes: "route", usage: "chart" };

export function GatewayView(actions: GatewayCallbacks) {
  return <div class="gateway-workspace">
    {mapSignal(gatewaySection, section => <nav class="gateway-sections" aria-label="Gateway sections">
      {gatewaySections.map(([id, label]) =>
        <a href={`#gateway/${id}`} aria-current={section === id ? "page" : undefined} onClick={(event: MouseEvent) => {
          event.preventDefault();
          actions.onSelect(id);
        }}><Icon name={sectionIcons[id]}/>{label}</a>)}
    </nav>)}
    <div class="gateway-content">
      <div class="gateway-toolbar">
        <h2>{mapSignal(gatewaySection, section => gatewaySections.find(([id]) => id === section)?.[1] ?? "Overview")}</h2>
        {mapSignal(gatewayLoading, loading => <button disabled={loading} onClick={() => { void actions.onRefresh(); }}>
          <Icon name="replay"/>{loading ? "Refreshing…" : "Refresh"}
        </button>)}
      </div>
      {mapSignal(gatewayFeedback, message => <div role="status">{message}</div>)}
      {mapSignal(gatewaySection, section => mapSignal(gatewayBusy, busy => mapSignal(gatewaySnapshot, data => {
        switch (section) {
          case "plans": return <Plans data={data} actions={actions} busy={busy}/>;
          case "routes": return <Routes data={data}/>;
          case "usage": return <Usage data={data} actions={actions} busy={busy}/>;
          default: return <Overview data={data} actions={actions} busy={busy}/>;
        }
      })))}
    </div>
  </div>;
}
