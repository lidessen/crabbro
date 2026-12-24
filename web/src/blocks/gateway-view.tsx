import { Icon } from "./workbench-icons";
import { mapSignal, signal } from "meowjsx/signal";
import { WorkbenchPanel } from "./workbench-panel";
import { GatewayOverview } from "./gateway/overview";
import { GatewayPlans } from "./gateway/plans";
import "./gateway.css";
import {
  emptyAnswer, gatewaySections, type Freshness, type GatewayCallbacks, type GatewaySnapshot,
  type UsageBucketView, type UsageWindow,
} from "../gateway-contract";
import { gatewayBusy, gatewayFeedback, gatewayLoading, gatewaySnapshot, usageWindow } from "../gateway-store";
import { gatewaySection } from "../navigation";

const windows: readonly UsageWindow[] = ["1h", "24h", "7d"];
const expandedRoute = signal("");
const count = new Intl.NumberFormat();
const percent = new Intl.NumberFormat(undefined, { style: "percent", maximumFractionDigits: 1 });

function FreshnessNote({ freshness }: { freshness: Freshness }) {
  return freshness === "stale" ? <p class="gateway-stale">Last successful answer · latest refresh failed</p> : null;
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

const sectionIcons = { overview: "server", plans: "sliders", routes: "route", usage: "chart" } as const;

export function GatewayView(actions: GatewayCallbacks) {
  return <div class="gw-shell">
    <div class="gw-subnav">
      {mapSignal(gatewaySection, section => <nav class="gw-nav" aria-label="Gateway sections">
        {gatewaySections.map(([id, label]) =>
          <a
            href={`#gateway/${id}`}
            class={`gw-tab${section === id ? " is-active" : ""}`}
            aria-current={section === id ? "page" : undefined}
            onClick={(event: MouseEvent) => {
              event.preventDefault();
              actions.onSelect(id);
            }}
          >
            <Icon name={sectionIcons[id]}/>
            <span>{label}</span>
          </a>)}
      </nav>)}
      <div class="gw-nav-actions">
        {mapSignal(gatewayLoading, loading => <button
          type="button"
          class="gw-btn"
          disabled={loading}
          onClick={() => { void actions.onRefresh(); }}
        >
          <Icon name="replay"/>
          <span>{loading ? "Refreshing…" : "Refresh"}</span>
        </button>)}
      </div>
    </div>
    {mapSignal(gatewayFeedback, message => <div class="gw-feedback" role="status">{message}</div>)}
    <div class="gw-body">
      {mapSignal(gatewaySection, section => mapSignal(gatewayBusy, busy => mapSignal(gatewaySnapshot, data => {
        switch (section) {
          case "plans": return <GatewayPlans data={data} actions={actions} busy={busy}/>;
          case "routes": return <Routes data={data}/>;
          case "usage": return <Usage data={data} actions={actions} busy={busy}/>;
          default: return <GatewayOverview data={data} actions={actions} busy={busy}/>;
        }
      })))}
    </div>
  </div>;
}
