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
  type ResetCouponView,
  type ResetGuardView,
  type ResetHistoryView,
  type ResetQuotaResult,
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

export interface ResetPreviewState {
  plan: string;
  scope: string;
  loading: boolean;
  result?: ResetQuotaResult;
  error?: string;
}

/** Selection survives quota refreshes and gateway actions; only a row click writes it. */
export const selectedPlanId = signal("");

/** Active inline dry-run preview before redeeming a reset coupon. */
export const resetPreview = signal<ResetPreviewState | null>(null);

/** Monotonically increasing token invalidating stale dry-run and redeem responses. */
let previewSeq = 0;

export function clearResetPreview() {
  previewSeq += 1;
  resetPreview.value = null;
}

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

function planCoupons(plan: PlanView): ResetCouponView[] {
  if (plan.resets && plan.resets.length > 0) return [...plan.resets];
  if (plan.resetScopes && plan.resetScopes.length > 0) {
    return plan.resetScopes.map(scope => ({ scope }));
  }
  return [];
}

function scopeCounts(coupons: readonly ResetCouponView[]): [string, number][] {
  const counts = new Map<string, number>();
  for (const coupon of coupons) {
    counts.set(coupon.scope, (counts.get(coupon.scope) ?? 0) + 1);
  }
  return [...counts.entries()].sort(([a], [b]) => a.localeCompare(b));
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

function ResetPolicySummary({ plan }: { plan: PlanView }) {
  const auto = plan.autoReset;
  const safeguard = auto?.safeguard;
  const autoText = !auto
    ? "Not configured"
    : auto.enabled
      ? [
        "Enabled",
        auto.scopes && auto.scopes.length > 0 ? `scopes: ${auto.scopes.join(", ")}` : "",
        auto.expiringWithin ? `expiring within ${auto.expiringWithin}` : "",
        auto.minInterval ? `min interval ${auto.minInterval}` : "",
      ].filter(Boolean).join(" · ")
      : "Disabled";
  const safeguardText = !safeguard
    ? "Not configured"
    : safeguard.enabled
      ? [
        "Enabled",
        safeguard.minUsedPercent !== undefined ? `min used ${safeguard.minUsedPercent}%` : "",
        safeguard.leadTime ? `lead ${safeguard.leadTime}` : "",
      ].filter(Boolean).join(" · ")
      : "Disabled";
  const reminderLead = plan.quotaReminder?.leadTime || "Default";
  return (
    <div class="gw-reset-policy" aria-label="Reset policy">
      <p class="gw-plan-info-line">
        <span class="gw-plan-info-label gw-reset-label">Auto-reset:</span>
        <span>{autoText}</span>
      </p>
      <p class="gw-plan-info-line">
        <span class="gw-plan-info-label gw-reset-label">Safeguard:</span>
        <span>{safeguardText}</span>
      </p>
      <p class="gw-plan-info-line">
        <span class="gw-plan-info-label gw-reset-label">Reminder:</span>
        <span>{reminderLead}</span>
      </p>
    </div>
  );
}

function ResetPreviewPanel({ plan, preview, disabled, actions }: {
  plan: PlanView;
  preview: ResetPreviewState;
  disabled: boolean;
  actions: GatewayCallbacks;
}) {
  const expiry = formatTime(preview.result?.couponExpiresAt);
  const confirmDisabled = disabled || preview.loading || !preview.result || Boolean(preview.result.error);
  return (
    <div class="gw-reset-preview" role="region" aria-label="Quota reset preview">
      <p class="gw-reset-preview-title">
        {preview.loading
          ? `Previewing ${preview.scope} reset for ${plan.name}…`
          : `Confirm ${preview.scope} reset for ${plan.name}`}
      </p>
      {preview.error ? <p class="gw-plan-error" role="alert">{preview.error}</p> : null}
      {!preview.loading && preview.result ? (
        <div class="gw-reset-preview-meta">
          <span>{`Coupons available: ${preview.result.couponsAvailable}`}</span>
          <span>{`Selected coupon expiry: ${expiry || "Unknown"}`}</span>
        </div>
      ) : null}
      <div class="gw-plan-actions">
        <button
          type="button"
          class="gw-btn"
          disabled={confirmDisabled}
          onClick={() => {
            const seq = ++previewSeq;
            resetPreview.value = { ...preview, loading: true, error: undefined };
            void actions.onResetQuota(plan.id, preview.scope, false).then(result => {
              if (seq !== previewSeq) return;
              if (result.error) {
                resetPreview.value = { plan: plan.id, scope: preview.scope, loading: false, result, error: result.error };
              } else if (!result.redeemed) {
                resetPreview.value = {
                  plan: plan.id,
                  scope: preview.scope,
                  loading: false,
                  result,
                  error: "Provider did not redeem the reset.",
                };
              } else {
                clearResetPreview();
              }
            }).catch(error => {
              if (seq !== previewSeq) return;
              const message = error instanceof Error && error.message.trim() !== ""
                ? error.message
                : "Quota reset failed.";
              resetPreview.value = { plan: plan.id, scope: preview.scope, loading: false, result: preview.result, error: message };
            });
          }}
        >
          Confirm redemption
        </button>
        <button
          type="button"
          class="gw-btn"
          onClick={() => { clearResetPreview(); }}
        >
          Cancel
        </button>
      </div>
    </div>
  );
}

function RecoveryActions({ plan, disabled, actions }: {
  plan: PlanView;
  disabled: boolean;
  actions: GatewayCallbacks;
}) {
  const supportsReset = Boolean(plan.supportsReset);
  const quotaMissing = plan.quotaFreshness === "unknown";
  const coupons = quotaMissing ? [] : planCoupons(plan);
  const counts = scopeCounts(coupons);
  const remaining = plan.resetsRemaining ?? coupons.length;
  const listError = plan.resetListError?.trim() ?? "";
  const countUnavailable = supportsReset && (quotaMissing || (remaining === 0 && listError !== ""));
  const soonest = quotaMissing ? "" : formatTime(plan.soonestResetExpiry);
  const scopes = counts.map(([scope]) => scope);
  const quotaDisabled = disabled || plan.quotaFreshness !== "fresh" || !supportsReset;
  const reminders = plan.reminders ?? [];

  let availabilityText = "";
  if (!supportsReset) {
    availabilityText = "Quota reset unsupported";
  } else if (countUnavailable) {
    availabilityText = "Reset coupon count unavailable";
  } else {
    const parts = [`Reset coupons remaining: ${remaining}`];
    for (const [scope, total] of counts) {
      parts.push(`${scope}: ${total}`);
    }
    availabilityText = parts.join(" · ");
  }

  return (
    <section class="gw-plan-section" aria-label="Recovery and reset actions">
      <div class="gw-section-bar">
        <div class="gw-section-title-group">
          <span class="gw-section-label">Recovery &amp; reset bank</span>
          {supportsReset && !countUnavailable ? <span class="gw-pill">{remaining}</span> : null}
        </div>
        {!supportsReset ? <span class="gw-pane-meta">Unsupported</span> : null}
      </div>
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
          {supportsReset ? scopes.map(scope => (
            <button
              type="button"
              class="gw-btn"
              key={scope}
              disabled={quotaDisabled}
              onClick={() => {
                const seq = ++previewSeq;
                resetPreview.value = { plan: plan.id, scope, loading: true };
                void actions.onResetQuota(plan.id, scope, true).then(result => {
                  if (seq !== previewSeq) return;
                  resetPreview.value = {
                    plan: plan.id,
                    scope,
                    loading: false,
                    result,
                    error: result.error,
                  };
                }).catch(error => {
                  if (seq !== previewSeq) return;
                  const message = error instanceof Error && error.message.trim() !== ""
                    ? error.message
                    : "Failed to preview quota reset.";
                  resetPreview.value = { plan: plan.id, scope, loading: false, error: message };
                });
              }}
            >
              {`Redeem quota reset${scope ? ` · ${scope}` : ""}`}
            </button>
          )) : null}
        </div>

        <p class="gw-plan-info-muted" data-reset-state={!supportsReset ? "unsupported" : countUnavailable ? "unavailable" : remaining === 0 ? "empty" : "available"}>
          {availabilityText}
        </p>
        {supportsReset && soonest ? (
          <p class="gw-plan-info-muted">{`Soonest coupon expiry: ${soonest}`}</p>
        ) : null}
        {listError ? (
          <p class="gw-plan-error" role="alert">{`Reset coupon list: ${listError}`}</p>
        ) : null}

        {mapSignal(resetPreview, preview => preview && preview.plan === plan.id
          ? <ResetPreviewPanel plan={plan} preview={preview} disabled={quotaDisabled} actions={actions} />
          : null)}

        {supportsReset && coupons.length > 0 ? (
          <div class="gw-reset-list" aria-label="Reset coupons">
            {coupons.map((coupon, index) => {
              const expiry = formatTime(coupon.expiresAt);
              return (
                <div class="gw-reset-item" key={`${coupon.scope}-${coupon.expiresAt ?? "none"}-${index}`}>
                  <span class="gw-reset-scope">{coupon.scope}</span>
                  <span class="gw-reset-meta">{expiry ? `Expires ${expiry}` : "No expiry reported"}</span>
                </div>
              );
            })}
          </div>
        ) : null}

        {reminders.length > 0 ? (
          <div class="gw-reset-reminders" aria-label="Quota reminders">
            <span class="gw-reset-subhead">Quota reminders</span>
            {reminders.map((reminder, index) => {
              const expiry = formatTime(reminder.expiresAt);
              return (
                <div class="gw-reset-reminder" key={`${reminder.kind}-${reminder.scope ?? ""}-${index}`}>
                  <span class="gw-reset-reminder-msg">{reminder.message}</span>
                  <span class="gw-reset-meta">
                    {[
                      reminder.scope ?? "",
                      reminder.remainingPct !== undefined ? `${reminder.remainingPct}% remaining` : "",
                      expiry ? `Expires ${expiry}` : "",
                    ].filter(Boolean).join(" · ")}
                  </span>
                </div>
              );
            })}
          </div>
        ) : null}

        <ResetPolicySummary plan={plan} />
      </div>
    </section>
  );
}

function ResetHistoryAndGuards({ plan, data, busy, actions }: {
  plan: PlanView;
  data: GatewaySnapshot;
  busy: boolean;
  actions: GatewayCallbacks;
}) {
  const historyFreshness = data.resetHistoryFreshness ?? "unknown";
  const guardsFreshness = data.resetGuardsFreshness ?? "unknown";
  const history: readonly ResetHistoryView[] = historyFreshness === "unknown"
    ? []
    : (data.resetHistory ?? []).filter(entry => entry.plan === plan.id);
  const guards: readonly ResetGuardView[] = guardsFreshness === "unknown"
    ? []
    : (data.resetGuards ?? []).filter(guard => !guard.plan || guard.plan === plan.id);

  return (
    <>
      <section class="gw-plan-section" aria-label="Reset history">
        <div class="gw-section-bar">
          <div class="gw-section-title-group">
            <span class="gw-section-label">Reset history</span>
            {historyFreshness !== "unknown" ? <span class="gw-pill">{history.length}</span> : null}
          </div>
          {historyFreshness === "stale" ? <StaleNote freshness={historyFreshness} /> : null}
        </div>
        {historyFreshness === "unknown" ? (
          <p class="gw-empty">{emptyAnswer("Reset history", historyFreshness)}</p>
        ) : history.length === 0 ? (
          <p class="gw-empty">No reset attempts recorded for this plan.</p>
        ) : (
          <div class="gw-reset-list">
            {history.map(entry => {
              const started = formatTime(entry.startedAt);
              const couponExpiry = formatTime(entry.couponExpiresAt);
              return (
                <div class="gw-reset-item" key={entry.id}>
                  <span class="gw-reset-scope">{`${entry.scope} · ${entry.outcome}`}</span>
                  <span class="gw-reset-meta">
                    {[
                      entry.automatic ? "Automatic" : "Manual",
                      started,
                      couponExpiry ? `Coupon expiry ${couponExpiry}` : "",
                    ].filter(Boolean).join(" · ")}
                  </span>
                </div>
              );
            })}
          </div>
        )}
      </section>

      <section class="gw-plan-section" aria-label="Reset guards">
        <div class="gw-section-bar">
          <div class="gw-section-title-group">
            <span class="gw-section-label">Reset guards</span>
            {guardsFreshness !== "unknown" ? <span class="gw-pill">{guards.length}</span> : null}
          </div>
          {guardsFreshness === "stale" ? <StaleNote freshness={guardsFreshness} /> : null}
        </div>
        {guardsFreshness === "unknown" ? (
          <p class="gw-empty">{emptyAnswer("Reset guards", guardsFreshness)}</p>
        ) : guards.length === 0 ? (
          <p class="gw-empty">No reset guards for this plan.</p>
        ) : (
          <div class="gw-reset-list">
            {guards.map(guard => (
              <div class="gw-reset-item gw-reset-guard" key={guard.id}>
                <div class="gw-reset-guard-info">
                  <span class="gw-reset-scope">{guard.id}</span>
                  <span class="gw-reset-meta">
                    {[
                      guard.scope || "",
                      guard.active ? "Active (in progress)" : "Inactive (stuck)",
                    ].filter(Boolean).join(" · ")}
                  </span>
                </div>
                <button
                  type="button"
                  class="gw-btn"
                  disabled={busy || guardsFreshness !== "fresh" || guard.active}
                  onClick={() => { void actions.onAction("clearResetGuard", { id: guard.id }); }}
                >
                  Clear guard
                </button>
              </div>
            ))}
          </div>
        )}
      </section>
    </>
  );
}

function PlanDetail({ plan, data, disabled, busy, actions }: {
  plan: PlanView;
  data: GatewaySnapshot;
  disabled: boolean;
  busy: boolean;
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
      <ResetHistoryAndGuards plan={plan} data={data} busy={busy} actions={actions} />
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
                    onClick={() => {
                      if (selectedPlanId.value !== plan.id) clearResetPreview();
                      selectedPlanId.value = plan.id;
                    }}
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
            ? <PlanDetail plan={selected} data={data} disabled={disabled} busy={busy} actions={actions} />
            : <p class="gw-empty">
              {emptyAnswer("Plans", data.plansFreshness, gatewayOff, "~/.crabbro/gateway/plans/")}
            </p>}
        </section>
      </div>
    );
  });
}
