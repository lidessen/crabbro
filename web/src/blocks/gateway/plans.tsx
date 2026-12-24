import { Icon } from "../workbench-icons";
import { mapSignal, signal } from "meowjsx/signal";
import {
  emptyAnswer,
  isProviderQuotaWindow,
  primaryQuotaWindow,
  quotaWindowStatus,
  type Freshness,
  type GatewayCallbacks,
  type GatewaySnapshot,
  type KeyState,
  type PlanState,
  type PlanView,
  type QuotaStatus,
  type QuotaWindowState,
} from "../../gateway-contract";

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

const stateLabels: Record<QuotaWindowState, string> = {
  ok: "Ok",
  warn: "Warn",
  critical: "Critical",
};

/** Selection survives quota refreshes and gateway actions; only a row click writes it. */
export const selectedPlanId = signal("");

function planTone(state: PlanState): "ok" | "bad" | "muted" {
  if (state === "ready" || state === "cooldownEnded") return "ok";
  if (state === "unhealthy" || state === "missingCredential" || state === "cooling") return "bad";
  return "muted";
}

function formatTime(value?: string): string {
  if (!value) return "";
  const time = new Date(value).getTime();
  return Number.isFinite(time) ? new Date(time).toLocaleString() : "";
}

function StaleNote({ freshness }: { freshness: Freshness }) {
  return freshness === "stale" ? (
    <p class="gw-stale-note">Last successful answer · latest refresh failed</p>
  ) : null;
}

function StateBadge({ state }: { state: PlanState }) {
  const tone = planTone(state);
  return (
    <span class={`gw-plan-badge is-${tone}`}>
      <span class={`gw-dot is-${tone}`} aria-hidden="true" />
      <span>{planLabels[state]}</span>
    </span>
  );
}

function QuotaTrack({ status, state }: { status: QuotaStatus; state?: QuotaWindowState }) {
  const tone = status.kind === "unknown"
    ? "unknown"
    : status.kind === "exhausted" || state === "critical" ? "bad" : "ok";
  return (
    <span class={`gw-quota-track is-${tone}`} aria-hidden="true">
      {status.ratio !== null && status.ratio > 0
        ? <span class="gw-quota-fill" style={{ width: `${Math.round(status.ratio * 1000) / 10}%` }} />
        : null}
    </span>
  );
}

function QuotaWindows({ plan }: { plan: PlanView }) {
  const hasKnownLocal = plan.quotaWindows.some(
    quotaWindow => !isProviderQuotaWindow(quotaWindow) && quotaWindowStatus(plan, quotaWindow).kind !== "unknown",
  );
  const hasProviderWindow = plan.quotaWindows.some(isProviderQuotaWindow);
  const metaLabel = plan.quotaFreshness === "stale"
    ? "Stale provider quota"
    : plan.quotaFreshness === "unknown"
      ? (hasKnownLocal ? (hasProviderWindow ? "Provider quota unknown" : "") : "Quota unknown")
      : "";
  return (
    <section class="gw-plan-section" aria-label="Quota windows">
      <div class="gw-section-bar">
        <div class="gw-section-title-group">
          <span class="gw-section-label">Quota windows</span>
          <span class="gw-pill">{plan.quotaWindows.length}</span>
        </div>
        {metaLabel ? <span class="gw-pane-meta">{metaLabel}</span> : null}
      </div>
      {plan.quotaWindows.length === 0
        ? <p class="gw-empty">No quota windows reported.</p>
        : <div class="gw-quota-list">
          {plan.quotaWindows.map((quotaWindow, index) => {
            const status = quotaWindowStatus(plan, quotaWindow);
            const reset = formatTime(quotaWindow.resetAt);
            return (
              <div class="gw-quota-item" data-state={status.kind} key={`${quotaWindow.name}-${index}`}>
                <div class="gw-quota-item-head">
                  <span class="gw-quota-name">{quotaWindow.name}</span>
                  <span class="gw-quota-source">{quotaWindow.source}</span>
                  <span class={`gw-quota-state is-${status.kind}`}>
                    {status.kind === "unknown" ? "Unknown" : stateLabels[quotaWindow.state!]}
                  </span>
                  <span class={`gw-quota-value is-${status.kind}`}>{status.label}</span>
                </div>
                <QuotaTrack status={status} state={quotaWindow.state} />
                {reset ? <p class="gw-quota-reset">Resets {reset}</p> : null}
              </div>
            );
          })}
        </div>}
    </section>
  );
}

function BillingAndKey({ plan, disabled, actions }: {
  plan: PlanView;
  disabled: boolean;
  actions: GatewayCallbacks;
}) {
  const key = plan.keyState;
  const expiryTime = formatTime(plan.billing?.expiresAt);
  const expiry = expiryTime && plan.billing?.expiresAt
    ? ` · ${new Date(plan.billing.expiresAt).getTime() > Date.now() ? "Expires" : "Expired"} ${expiryTime}`
    : "";
  return (
    <section class="gw-plan-section" aria-label="Billing and key status">
      <div class="gw-section-bar"><span class="gw-section-label">Billing &amp; key status</span></div>
      <div class="gw-plan-info">
        <p class="gw-plan-info-line">
          <span class="gw-plan-info-label">Billing:</span>
          <span>{plan.billingSummary || "Unspecified"}{expiry}</span>
        </p>
        {key ? (
          <>
            <p class="gw-plan-info-line">
              <span class="gw-plan-info-label">Key:</span>
              <span class="gw-plan-key">{key.id} · {keyLabels[key.state]}</span>
            </p>
            <div class="gw-plan-actions">
              <button
                type="button"
                class="gw-btn"
                disabled={disabled}
                onClick={() => {
                  void actions.onAction("setKeyDisabled", { plan: plan.id, key: key.id, disabled: key.state !== "disabled" });
                }}
              >
                <Icon name="switch" />
                <span>{key.state === "disabled" ? "Enable key" : "Disable key"}</span>
              </button>
              <button
                type="button"
                class="gw-btn"
                disabled={disabled}
                onClick={() => {
                  void actions.onAction("resetKeyCooldown", { plan: plan.id, key: key.id });
                }}
              >
                <Icon name="undo" />
                <span>Reset key cooldown</span>
              </button>
            </div>
          </>
        ) : (
          <p class="gw-plan-info-line">
            <span class="gw-plan-info-label">Key:</span>
            <span class="gw-plan-info-muted">No key reported.</span>
          </p>
        )}
      </div>
    </section>
  );
}

function RecoveryActions({ plan, disabled, actions }: {
  plan: PlanView;
  disabled: boolean;
  actions: GatewayCallbacks;
}) {
  const scopes = [...new Set(plan.resetScopes ?? [])];
  const quotaDisabled = disabled || plan.quotaFreshness !== "fresh";
  return (
    <section class="gw-plan-section" aria-label="Recovery and reset actions">
      <div class="gw-section-bar"><span class="gw-section-label">Recovery &amp; reset actions</span></div>
      <div class="gw-plan-info">
        <div class="gw-plan-actions">
          <button
            type="button"
            class="gw-btn"
            disabled={disabled}
            onClick={() => { void actions.onAction("resetPlanCooldown", { plan: plan.id }); }}
          >
            <Icon name="undo" />
            <span>Reset plan cooldown</span>
          </button>
          {scopes.map(scope => (
            <button
              type="button"
              class="gw-btn"
              key={scope}
              disabled={quotaDisabled}
              onClick={() => {
                if (window.confirm(`Redeem a quota reset for ${plan.name}${scope ? ` (${scope})` : ""}?`)) {
                  void actions.onAction("resetQuota", { plan: plan.id, scope });
                }
              }}
            >
              {`Redeem quota reset${scope ? ` · ${scope}` : ""}`}
            </button>
          ))}
        </div>
        {scopes.length === 0 ? <p class="gw-plan-info-muted">No quota resets available.</p> : null}
      </div>
    </section>
  );
}

function PlanDetail({ plan, disabled, actions }: {
  plan: PlanView;
  disabled: boolean;
  actions: GatewayCallbacks;
}) {
  return (
    <div class="gw-plan-detail-body">
      <header class="gw-plan-detail-head">
        <div class="gw-plan-detail-title">
          <h2 class="gw-heading">{plan.name}</h2>
          <StateBadge state={plan.state} />
        </div>
        {plan.description ? <p class="gw-plan-description">{plan.description}</p> : null}
        {plan.lastQuotaError ? (
          <p class="gw-plan-error" role="alert">{plan.lastQuotaError}</p>
        ) : null}
        {plan.quotaFreshness === "stale" ? <p class="gw-stale-note">Provider quota is stale</p> : null}
      </header>
      <QuotaWindows plan={plan} />
      <BillingAndKey plan={plan} disabled={disabled} actions={actions} />
      <RecoveryActions plan={plan} disabled={disabled} actions={actions} />
    </div>
  );
}

function plansEmptyCopy(freshness: Freshness, gatewayOff: boolean): string {
  if (freshness === "unknown") return "Plans are temporarily unavailable.";
  if (freshness === "stale") return "No plans in the last successful answer.";
  if (gatewayOff) return "Gateway is off.";
  return "No plans listed.";
}

export function GatewayPlans({ data, actions, busy }: {
  data: GatewaySnapshot;
  actions: GatewayCallbacks;
  busy: boolean;
}) {
  const plansUnavailable = data.plansFreshness === "unknown";
  const plans = plansUnavailable ? [] : (data.plans ?? []);
  const gatewayOff = data.statusFreshness === "fresh" && !data.status.enabled;
  const disabled = busy || data.plansFreshness !== "fresh" || data.statusFreshness !== "fresh" || gatewayOff;

  return mapSignal(selectedPlanId, id => {
    const selected = plans.find(plan => plan.id === id) ?? plans[0] ?? null;
    return (
      <div class="gw-plans">
        <aside class="gw-plans-list" aria-label="Plans">
          <div class="gw-plans-list-head">
            <div class="gw-section-title-group">
              <span class="gw-section-label">Plans</span>
              {!plansUnavailable && data.plans !== null ? (
                <span class="gw-pill">{plans.length}</span>
              ) : null}
            </div>
            <button
              type="button"
              class="gw-btn"
              disabled={disabled}
              onClick={() => { void actions.onAction("refreshQuotas", undefined); }}
            >
              <Icon name="replay" />
              <span>Refresh quotas</span>
            </button>
          </div>
          {data.plansFreshness === "stale" ? (
            <div class="gw-plans-stale"><StaleNote freshness={data.plansFreshness} /></div>
          ) : null}
          {plans.length === 0
            ? <p class="gw-empty">{plansEmptyCopy(data.plansFreshness, gatewayOff)}</p>
            : <div class="gw-plans-rows">
              {plans.map(plan => {
                const primary = primaryQuotaWindow(plan);
                const active = selected?.id === plan.id;
                return (
                  <button
                    type="button"
                    class={`gw-plan-row${active ? " is-selected" : ""}`}
                    aria-pressed={active ? "true" : "false"}
                    key={plan.id}
                    onClick={() => { selectedPlanId.value = plan.id; }}
                  >
                    <span class="gw-plan-row-head">
                      <span class="gw-plan-row-name">{plan.name}</span>
                      <StateBadge state={plan.state} />
                    </span>
                    <span class="gw-plan-row-quota">
                      <QuotaTrack status={primary.status} state={primary.quotaWindow?.state} />
                      <span class={`gw-plan-row-meta is-${primary.status.kind}`}>
                        {primary.quotaWindow ? `${primary.quotaWindow.name} · ` : ""}{primary.status.label}
                      </span>
                    </span>
                    <span class="gw-plan-row-billing">Billing: {plan.billingSummary || "Unspecified"}</span>
                    {plan.quotaFreshness === "stale" ? (
                      <span class="gw-plan-row-notice">Provider quota is stale</span>
                    ) : null}
                  </button>
                );
              })}
            </div>}
        </aside>
        <section class="gw-plans-detail" aria-label="Plan details">
          {selected
            ? <PlanDetail plan={selected} disabled={disabled} actions={actions} />
            : <p class="gw-empty">
              {emptyAnswer("Plans", data.plansFreshness, gatewayOff, "~/.crabbro/gateway/plans/")}
            </p>}
        </section>
      </div>
    );
  });
}
