import { Icon } from "../workbench-icons";
import { derived, signal, unwrap, type MaybeSignal } from "meowjsx/signal";
import {
  emptyAnswer,
  type Freshness,
  type GatewaySnapshot,
  type RouteTargetView,
  type RouteView,
} from "../../gateway-contract";

/** Selection survives refreshes and gateway actions; only a row click writes it. */
export const selectedRouteId = signal("");

function StaleNote({ freshness }: { freshness: Freshness }) {
  return freshness === "stale" ? (
    <p class="gw-stale-note">Last successful answer · latest refresh failed</p>
  ) : null;
}

function RouteStatus({ enabled }: { enabled: boolean }) {
  return (
    <span class={`gw-route-status is-${enabled ? "ok" : "off"}`}>
      <span class={`gw-dot is-${enabled ? "ok" : "muted"}`} aria-hidden="true" />
      <span>{enabled ? "Enabled" : "Disabled"}</span>
    </span>
  );
}

function TargetStep({ target, index, total }: {
  target: RouteTargetView;
  index: number;
  total: number;
}) {
  const tiers = target.whenTier ?? [];
  return (
    <li
      key={`${target.plan}-${target.model}-${index}`}
      class={`gw-route-target${target.enabled ? "" : " is-disabled"}`}
      data-enabled={target.enabled ? "true" : "false"}
    >
      <div class="gw-route-step" aria-hidden="true">
        <span class="gw-route-step-index">{index + 1}</span>
      </div>
      <div class="gw-route-target-body">
        <div class="gw-route-target-head">
          <span class="gw-route-target-order">Step {index + 1} of {total}</span>
          <RouteStatus enabled={target.enabled} />
        </div>
        <div class="gw-route-target-grid">
          <div class="gw-route-target-field">
            <span class="gw-route-field-label">Plan</span>
            <code class="gw-route-field-value is-mono">{target.plan}</code>
          </div>
          <div class="gw-route-target-field">
            <span class="gw-route-field-label">Model</span>
            <code class="gw-route-field-value is-mono">{target.model}</code>
          </div>
          <div class="gw-route-target-field">
            <span class="gw-route-field-label">Priority</span>
            <span class="gw-route-field-value is-mono">{target.priority}</span>
          </div>
          {target.endpointProtocol ? (
            <div class="gw-route-target-field">
              <span class="gw-route-field-label">Protocol</span>
              <span class="gw-route-field-value is-mono">{target.endpointProtocol}</span>
            </div>
          ) : null}
          <div class="gw-route-target-field is-wide">
            <span class="gw-route-field-label">Tiers</span>
            <span class="gw-route-tiers">
              {tiers.length > 0
                ? tiers.map(tier => <span class="gw-route-tier" key={tier}>{tier}</span>)
                : <span class="gw-route-tier-all">All tiers</span>}
            </span>
          </div>
        </div>
      </div>
    </li>
  );
}

function RouteDetail({ route, freshness, gatewayOff }: {
  route: RouteView;
  freshness: Freshness;
  gatewayOff: boolean;
}) {
  const targets = route.targets ?? [];
  const distinctId = Boolean(route.id && route.id !== route.name);
  return (
    <div class="gw-route-detail-body">
      <header class="gw-route-detail-head">
        <div class="gw-route-detail-title">
          <h2 class="gw-heading">{route.name || route.id}</h2>
          <RouteStatus enabled={route.enabled} />
        </div>
        {distinctId ? (
          <p class="gw-route-id-line">
            <span class="gw-route-field-label">ID</span>
            <code class="gw-route-id">{route.id}</code>
          </p>
        ) : null}
        <dl class="gw-route-facts">
          <div><dt>Priority</dt><dd class="is-mono">{route.priority}</dd></div>
          <div><dt>Family</dt><dd>{route.family || "Any family"}</dd></div>
          {route.preset ? <div><dt>Preset</dt><dd class="is-mono">{route.preset}</dd></div> : null}
          <div><dt>Policy</dt><dd>{route.fallback ? "Fallback candidates configured" : "No fallback"}</dd></div>
        </dl>
        {route.protocols?.length ? (
          <div class="gw-route-protocols">
            <span class="gw-route-field-label">Protocols</span>
            <span class="gw-route-protocol-list">
              {route.protocols.map(protocol => <code class="gw-route-protocol" key={protocol}>{protocol}</code>)}
            </span>
          </div>
        ) : null}
        {freshness === "stale" ? <StaleNote freshness={freshness} /> : null}
      </header>
      <section class="gw-route-chain" aria-label="Target chain">
        <div class="gw-section-bar">
          <div class="gw-section-title-group">
            <Icon name="route" />
            <span class="gw-section-label">Target Chain</span>
            <span class="gw-pill">{targets.length}</span>
          </div>
          <span class="gw-pane-meta">{targets.length > 0 ? "Configured order" : "No targets"}</span>
        </div>
        {targets.length === 0
          ? <p class="gw-empty">{emptyAnswer("Targets for this route", freshness, gatewayOff)}</p>
          : <ol class="gw-route-targets">
            {targets.map((target, index) => (
              <TargetStep
                target={target}
                index={index}
                total={targets.length}
              />
            ))}
          </ol>}
      </section>
    </div>
  );
}

function routesEmptyCopy(freshness: Freshness, gatewayOff: boolean): string {
  if (freshness === "unknown") return "Routes are temporarily unavailable.";
  if (freshness === "stale") return "No routes in the last successful answer.";
  if (gatewayOff) return "Gateway is off.";
  return "No routes listed.";
}

export function GatewayRoutes({ data: dataInput }: { data: MaybeSignal<GatewaySnapshot> }) {
  const dataSig = derived(() => unwrap(dataInput));

  return derived(() => {
    const data = dataSig.value;
    const routesUnavailable = data.routesFreshness === "unknown";
    const routes = routesUnavailable ? [] : (data.routes ?? []);
    const enabledCount = routes.filter(route => route.enabled).length;
    const gatewayOff = data.statusFreshness === "fresh" && !data.status.enabled;
    const selectedRouteSig = derived(() => routes.find(route => route.id === selectedRouteId.value) ?? routes[0] ?? null);

    return (
      <div class="gw-routes">
        <aside class="gw-routes-list" aria-label="Routes">
          <div class="gw-routes-list-head">
            <div class="gw-section-title-group">
              <Icon name="route" />
              <span class="gw-section-label">Routes</span>
              {!routesUnavailable && data.routes !== null ? (
                <span class="gw-pill">{routes.length}</span>
              ) : null}
            </div>
            {!routesUnavailable && routes.length > 0 ? (
              <span class="gw-pane-meta">{enabledCount}/{routes.length} enabled</span>
            ) : null}
          </div>
          {data.routesFreshness === "stale" ? (
            <div class="gw-routes-stale"><StaleNote freshness={data.routesFreshness} /></div>
          ) : null}
          {routes.length === 0
            ? <p class="gw-empty">{routesEmptyCopy(data.routesFreshness, gatewayOff)}</p>
            : <div class="gw-routes-rows">
              {routes.map(route => {
                const targets = route.targets ?? [];
                const isSelected = derived(() => selectedRouteSig.value?.id === route.id);
                return (
                  <button
                    type="button"
                    class={derived(() => `gw-route-row${isSelected.value ? " is-selected" : ""}${route.enabled ? "" : " is-disabled"}`)}
                    aria-expanded={derived(() => (selectedRouteId.value === route.id ? "true" : "false"))}
                    aria-controls="gw-route-detail"
                    data-enabled={route.enabled ? "true" : "false"}
                    key={route.id}
                    onClick={() => { selectedRouteId.value = route.id; }}
                  >
                    <span class="gw-route-row-head">
                      <span class="gw-route-row-name">{route.name || route.id}</span>
                      <RouteStatus enabled={route.enabled} />
                    </span>
                    <span class="gw-route-row-meta">
                      <span>Priority {route.priority}</span>
                      <span class="gw-route-sep" aria-hidden="true">·</span>
                      <span>{targets.length} {targets.length === 1 ? "target" : "targets"}</span>
                    </span>
                    {route.protocols?.length ? (
                      <span class="gw-route-row-protocols">{route.protocols.join(", ")}</span>
                    ) : null}
                    {route.fallback || route.preset ? (
                      <span class="gw-route-row-badges">
                        {route.fallback ? <span class="gw-route-tag">Fallback</span> : null}
                        {route.preset ? <span class="gw-route-tag is-mono">{route.preset}</span> : null}
                      </span>
                    ) : null}
                  </button>
                );
              })}
            </div>}
        </aside>
        <section class="gw-routes-detail" id="gw-route-detail" aria-label="Route details">
          {derived(() => {
            const selected = selectedRouteSig.value;
            return selected
              ? <RouteDetail route={selected} freshness={data.routesFreshness} gatewayOff={gatewayOff} />
              : <p class="gw-empty">
                {emptyAnswer("Routes", data.routesFreshness, gatewayOff, "~/.crabbro/gateway/routes/")}
              </p>;
          })}
        </section>
      </div>
    );
  });
}
