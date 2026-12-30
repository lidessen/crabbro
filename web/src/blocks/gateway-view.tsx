import { Icon } from "./workbench-icons";
import { derived } from "meowjsx/signal";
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
      <nav class="gw-nav" aria-label="Gateway sections">
        {gatewaySections.map(([id, label]) =>
          <a
            href={`#gateway/${id}`}
            class={derived(() => `gw-tab${gatewaySection.value === id ? " is-active" : ""}`)}
            aria-current={derived(() => (gatewaySection.value === id ? "page" : undefined))}
            onClick={(event: MouseEvent) => {
              event.preventDefault();
              actions.onSelect(id);
            }}
          >
            <Icon name={sectionIcons[id]}/>
            <span>{label}</span>
          </a>)}
      </nav>
      <div class="gw-nav-actions">
        <button
          type="button"
          class="gw-btn"
          disabled={gatewayLoading}
          onClick={() => { void actions.onRefresh(); }}
        >
          <Icon name="replay"/>
          <span>{derived(() => (gatewayLoading.value ? "Refreshing…" : "Refresh"))}</span>
        </button>
      </div>
    </div>
    <div class="gw-feedback" role="status">{gatewayFeedback}</div>
    <div class="gw-body">
      {derived(() => {
        switch (gatewaySection.value) {
          case "plans": return <GatewayPlans data={gatewaySnapshot} actions={actions} busy={gatewayBusy}/>;
          case "routes": return <GatewayRoutes data={gatewaySnapshot}/>;
          case "usage": return <GatewayUsage data={gatewaySnapshot} actions={actions} busy={gatewayBusy}/>;
          default: return <GatewayOverview data={gatewaySnapshot} actions={actions} busy={gatewayBusy}/>;
        }
      })}
    </div>
  </div>;
}
