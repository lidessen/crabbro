import { Icon } from "./workbench-icons";
import { mapSignal } from "meowjsx/signal";
import { GatewayOverview } from "./gateway/overview";
import { GatewayPlans } from "./gateway/plans";
import { GatewayRoutes } from "./gateway/routes";
import { GatewayUsage } from "./gateway/usage";
import "./gateway.css";
import { gatewaySections, type GatewayCallbacks } from "../gateway-contract";
import { gatewayBusy, gatewayFeedback, gatewayLoading, gatewaySnapshot } from "../gateway-store";
import { gatewaySection } from "../navigation";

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
          case "routes": return <GatewayRoutes data={data}/>;
          case "usage": return <GatewayUsage data={data} actions={actions} busy={busy}/>;
          default: return <GatewayOverview data={data} actions={actions} busy={busy}/>;
        }
      })))}
    </div>
  </div>;
}
