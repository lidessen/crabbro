import { Icon } from "../workbench-icons";
import { PlanIcon } from "./plan-icon";
import { derived, mapSignal, signal, unwrap, type MaybeSignal } from "meowjsx/signal";
import { theme } from "../../data";
import {
  emptyAnswer,
  formatQuotaWindowDetail,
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
  type QuotaWindowView,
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

type QuotaTone = "ok" | "warn" | "bad" | "unknown";

interface QuotaWindowEntry {
  quotaWindow: QuotaWindowView;
  status: QuotaStatus;
}

interface PairedQuotaWindows {
  fiveHour: QuotaWindowEntry | null;
  weekly: QuotaWindowEntry | null;
  extras: QuotaWindowEntry[];
}

function quotaToneRank(tone: QuotaTone): number {
  switch (tone) {
    case "bad": return 3;
    case "warn": return 2;
    case "ok": return 1;
    default: return 0;
  }
}

function quotaTone(status: QuotaStatus, state?: QuotaWindowState): QuotaTone {
  if (status.kind === "unknown") return "unknown";
  if (status.kind === "exhausted" || state === "critical" || status.ratio < 0.15) return "bad";
  if (state === "warn" || status.ratio < 0.35) return "warn";
  return "ok";
}

function worstQuotaTone(a: QuotaTone, b: QuotaTone): QuotaTone {
  return quotaToneRank(a) >= quotaToneRank(b) ? a : b;
}

function entryRatio(entry: QuotaWindowEntry): number | null {
  return entry.status.kind === "unknown" ? null : entry.status.ratio;
}

function isWorseOrTighter(
  candidateTone: QuotaTone,
  candidateRatio: number | null,
  baselineTone: QuotaTone,
  baselineRatio: number | null,
): boolean {
  if (candidateRatio === null) return false;
  const candidateRank = quotaToneRank(candidateTone);
  const baselineRank = quotaToneRank(baselineTone);
  if (candidateRank > baselineRank) return true;
  if (candidateRank < baselineRank) return false;
  return baselineRatio === null || candidateRatio < baselineRatio;
}

function findWorstExtraEntry(
  fiveHour: QuotaWindowEntry,
  weekly: QuotaWindowEntry,
  extras: readonly QuotaWindowEntry[],
): QuotaWindowEntry | null {
  const outerTone = quotaTone(fiveHour.status, fiveHour.quotaWindow.state);
  const innerTone = quotaTone(weekly.status, weekly.quotaWindow.state);
  const baselineTone = worstQuotaTone(outerTone, innerTone);
  const outerRatio = entryRatio(fiveHour);
  const innerRatio = entryRatio(weekly);
  const baselineRatio = outerRatio === null
    ? innerRatio
    : innerRatio === null
      ? outerRatio
      : Math.min(outerRatio, innerRatio);

  let best: QuotaWindowEntry | null = null;
  let bestTone: QuotaTone = baselineTone;
  let bestRatio: number | null = baselineRatio;

  for (const extra of extras) {
    const tone = quotaTone(extra.status, extra.quotaWindow.state);
    const ratio = entryRatio(extra);
    if (isWorseOrTighter(tone, ratio, bestTone, bestRatio)) {
      best = extra;
      bestTone = tone;
      bestRatio = ratio;
    }
  }

  return best;
}

/**
 * Semantic green / amber / red stroke colors harmonized with the frosted pearl
 * day and night surfaces (without mutating global theme tokens in overview-surface.css).
 */
function quotaRingColor(tone: QuotaTone, dark: boolean): string | undefined {
  switch (tone) {
    case "ok": return dark ? "#6ebd89" : "#2f7a4b";
    case "warn": return dark ? "#e2b45a" : "#a46b10";
    case "bad": return dark ? "#e07a6f" : "#a93f37";
    default: return undefined;
  }
}

function shortPercentLabel(status: QuotaStatus): string {
  if (status.kind === "unknown") return "—";
  if (status.kind === "exhausted") return "0%";
  if (status.ratio > 0 && status.ratio < 0.01) return "<1%";
  return `${Math.round(status.ratio * 100)}%`;
}

function conciseQuotaStatus(status: QuotaStatus): string {
  if (status.kind === "unknown") return "Unknown";
  if (status.kind === "exhausted") return "Exhausted";
  if (status.ratio > 0 && status.ratio < 0.01) return "<1%";
  return `${Math.round(status.ratio * 100)}%`;
}

function classifyQuotaWindow(name: string): "fiveHour" | "weekly" | null {
  const normalized = name.trim().toLowerCase();
  if (/(^|[^a-z0-9])(5\s*h|5\s*hours?|5-hour|five[\s_-]*hours?)($|[^a-z0-9])/.test(normalized)) {
    return "fiveHour";
  }
  if (/(^|[^a-z0-9])(7\s*d|7\s*days?|7-day|weekly|week)($|[^a-z0-9])/.test(normalized)) {
    return "weekly";
  }
  return null;
}

function isTighterEntry(candidate: QuotaWindowEntry, current: QuotaWindowEntry): boolean {
  if (candidate.status.kind === "unknown") return false;
  if (current.status.kind === "unknown") return true;
  return candidate.status.ratio < current.status.ratio;
}

function pairPlanQuotaWindows(plan: PlanView): PairedQuotaWindows {
  let fiveHour: QuotaWindowEntry | null = null;
  let weekly: QuotaWindowEntry | null = null;
  const extras: QuotaWindowEntry[] = [];

  for (const quotaWindow of plan.quotaWindows) {
    const entry: QuotaWindowEntry = {
      quotaWindow,
      status: quotaWindowStatus(plan, quotaWindow),
    };
    const slot = classifyQuotaWindow(quotaWindow.name);
    if (slot === "fiveHour") {
      if (!fiveHour) {
        fiveHour = entry;
      } else if (isTighterEntry(entry, fiveHour)) {
        extras.push(fiveHour);
        fiveHour = entry;
      } else {
        extras.push(entry);
      }
    } else if (slot === "weekly") {
      if (!weekly) {
        weekly = entry;
      } else if (isTighterEntry(entry, weekly)) {
        extras.push(weekly);
        weekly = entry;
      } else {
        extras.push(entry);
      }
    } else {
      extras.push(entry);
    }
  }

  return { fiveHour, weekly, extras };
}

function RingLegendGlyph({ role, tone, dark }: {
  role: "outer" | "inner";
  tone: QuotaTone;
  dark: boolean;
}) {
  const accent = quotaRingColor(tone, dark);
  const outerActive = role === "outer";
  return (
    <svg
      class={`gw-quota-glyph is-${role} is-${tone}`}
      width="12"
      height="12"
      viewBox="0 0 12 12"
      aria-hidden="true"
    >
      <circle
        cx="6"
        cy="6"
        r="4.75"
        fill="none"
        stroke={outerActive && accent ? accent : "currentColor"}
        stroke-width={outerActive ? "1.6" : "1"}
        stroke-opacity={outerActive ? (tone === "unknown" ? "0.7" : "1") : "0.24"}
        stroke-dasharray={outerActive && tone === "unknown" ? "2 1.8" : undefined}
      />
      <circle
        cx="6"
        cy="6"
        r="2.25"
        fill="none"
        stroke={!outerActive && accent ? accent : "currentColor"}
        stroke-width={!outerActive ? "1.6" : "1"}
        stroke-opacity={!outerActive ? (tone === "unknown" ? "0.7" : "1") : "0.24"}
        stroke-dasharray={!outerActive && tone === "unknown" ? "1.6 1.6" : undefined}
      />
    </svg>
  );
}

function RingCircle({
  cx,
  cy,
  r,
  strokeWidth,
  status,
  tone,
  dark,
  ringRole,
}: {
  cx: number;
  cy: number;
  r: number;
  strokeWidth: number;
  status: QuotaStatus;
  tone: QuotaTone;
  dark: boolean;
  ringRole?: "outer" | "inner";
}) {
  const circumference = 2 * Math.PI * r;
  const color = quotaRingColor(tone, dark);
  const ratio = status.kind === "known" ? status.ratio : 0;
  const dashOffset = circumference * (1 - ratio);
  const isUnknown = status.kind === "unknown";
  const isExhausted = status.kind === "exhausted";

  return (
    <g
      class={`gw-quota-ring-layer is-${tone}`}
      data-ring={ringRole}
      data-tone={tone}
    >
      <circle
        class={`gw-quota-ring-track is-${tone}`}
        cx={cx}
        cy={cy}
        r={r}
        fill="none"
        stroke={isExhausted && color ? color : "currentColor"}
        stroke-width={strokeWidth}
        stroke-opacity={isExhausted ? "0.28" : isUnknown ? "0.28" : "0.14"}
        stroke-dasharray={isUnknown ? "3 3" : undefined}
      />
      {!isUnknown && !isExhausted && ratio > 0 ? (
        <circle
          class={`gw-quota-ring-arc is-${tone}`}
          cx={cx}
          cy={cy}
          r={r}
          fill="none"
          stroke={color}
          stroke-width={strokeWidth}
          stroke-linecap="round"
          stroke-dasharray={`${Math.round(circumference * 100) / 100}`}
          stroke-dashoffset={`${Math.round(dashOffset * 100) / 100}`}
          transform={`rotate(-90 ${cx} ${cy})`}
        />
      ) : null}
    </g>
  );
}

function formatRingAriaLabel(
  label: string | undefined,
  status: QuotaStatus,
  secondary?: { label?: string; status: QuotaStatus },
): string {
  if (secondary) {
    const outerName = label || "5h";
    const innerName = secondary.label || "Weekly";
    return `Outer ring (${outerName}): ${status.label}. Inner ring (${innerName}): ${secondary.status.label}.`;
  }
  return label ? `${label}: ${status.label}` : status.label;
}

function QuotaTrack({
  status,
  state,
  label,
  size = "detail",
  secondary,
}: {
  status: QuotaStatus;
  state?: QuotaWindowState;
  label?: string;
  size?: "list" | "detail";
  secondary?: { status: QuotaStatus; state?: QuotaWindowState; label?: string };
}) {
  const outerTone = quotaTone(status, state);
  const innerTone = secondary ? quotaTone(secondary.status, secondary.state) : null;
  const overallTone = innerTone ? worstQuotaTone(outerTone, innerTone) : outerTone;
  const isDual = Boolean(secondary);
  const dim = isDual
    ? (size === "detail" ? 84 : 38)
    : (size === "detail" ? 56 : 32);
  const center = dim / 2;
  const ariaLabel = formatRingAriaLabel(label, status, secondary);

  const outerRadius = isDual
    ? (size === "detail" ? 35 : 15.25)
    : (size === "detail" ? 22.5 : 12.25);
  const outerStroke = isDual
    ? (size === "detail" ? 6 : 3.4)
    : (size === "detail" ? 5 : 3.25);
  const innerRadius = size === "detail" ? 25 : 9.5;
  const innerStroke = size === "detail" ? 6 : 3.4;

  const tightestStatus = secondary
    ? (secondary.status.kind === "unknown"
      ? status
      : status.kind === "unknown"
        ? secondary.status
        : secondary.status.ratio < status.ratio ? secondary.status : status)
    : status;
  const centerTone = secondary && innerTone ? worstQuotaTone(outerTone, innerTone) : outerTone;
  const showCenterText = size === "detail";

  return (
    <span
      class={`gw-quota-track is-${overallTone}${isDual ? " is-dual" : ""}`}
      data-tone={overallTone}
      data-mode={isDual ? "dual" : "single"}
    >
      {mapSignal(theme, currentTheme => {
        const dark = currentTheme === "dark";
        const centerColor = centerTone === "bad" ? quotaRingColor("bad", dark) : undefined;
        return (
          <svg
            class="gw-quota-svg"
            width={String(dim)}
            height={String(dim)}
            viewBox={`0 0 ${dim} ${dim}`}
            role="img"
            aria-label={ariaLabel}
          >
            <RingCircle
              cx={center}
              cy={center}
              r={outerRadius}
              strokeWidth={outerStroke}
              status={status}
              tone={outerTone}
              dark={dark}
              ringRole={isDual ? "outer" : undefined}
            />
            {secondary && innerTone ? (
              <RingCircle
                cx={center}
                cy={center}
                r={innerRadius}
                strokeWidth={innerStroke}
                status={secondary.status}
                tone={innerTone}
                dark={dark}
                ringRole="inner"
              />
            ) : null}
            {showCenterText ? (
              isDual ? (
                <text
                  class={`gw-quota-center-text is-dual is-${centerTone}`}
                  x={center}
                  y={center + 1}
                  text-anchor="middle"
                  dominant-baseline="middle"
                  fill={centerColor || "currentColor"}
                >
                  <tspan x={center} dy="-4" class="gw-quota-center-pct">
                    {shortPercentLabel(tightestStatus)}
                  </tspan>
                  <tspan x={center} dy="11" class="gw-quota-center-sub">
                    min
                  </tspan>
                </text>
              ) : (
                <text
                  class={`gw-quota-center-text is-${outerTone}`}
                  x={center}
                  y={center + 0.5}
                  text-anchor="middle"
                  dominant-baseline="middle"
                  fill={centerColor || "currentColor"}
                >
                  {shortPercentLabel(status)}
                </text>
              )
            ) : null}
          </svg>
        );
      })}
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

function QuotaResetLine({ resetAt }: { resetAt?: string }) {
  const reset = formatTime(resetAt);
  if (!reset) return null;
  return <p class="gw-quota-reset">{`Resets ${reset}`}</p>;
}

function DualQuotaLegendRow({
  role,
  entry,
  shortLabel,
  detail = false,
}: {
  role: "outer" | "inner";
  entry: QuotaWindowEntry;
  shortLabel: string;
  detail?: boolean;
}) {
  const tone = quotaTone(entry.status, entry.quotaWindow.state);
  const reset = formatTime(entry.quotaWindow.resetAt);
  const titleParts = [
    `${role === "outer" ? "Outer" : "Inner"} ring: ${entry.quotaWindow.name}`,
    entry.status.label,
    reset ? `Resets ${reset}` : "",
  ].filter(Boolean);

  if (!detail) {
    return (
      <span
        class={`gw-quota-pair-row is-${tone}`}
        data-ring={role}
        data-tone={tone}
        title={titleParts.join(" · ")}
      >
        {mapSignal(theme, currentTheme => (
          <RingLegendGlyph role={role} tone={tone} dark={currentTheme === "dark"} />
        ))}
        <span class="gw-quota-pair-name">{shortLabel}</span>
        <span class="gw-quota-pair-role">{role}</span>
        <span class={`gw-quota-pair-value is-${entry.status.kind}`}>{conciseQuotaStatus(entry.status)}</span>
      </span>
    );
  }

  return (
    <div
      class={`gw-quota-pair-detail is-${tone}`}
      data-ring={role}
      data-tone={tone}
      data-state={entry.status.kind}
    >
      <div class="gw-quota-item-head">
        {mapSignal(theme, currentTheme => (
          <RingLegendGlyph role={role} tone={tone} dark={currentTheme === "dark"} />
        ))}
        <span class="gw-quota-ring-tag">{role === "outer" ? "Outer · 5h" : "Inner · Weekly"}</span>
        <span class="gw-quota-name">{entry.quotaWindow.name}</span>
        <span class="gw-quota-source">{entry.quotaWindow.source}</span>
        <span class={`gw-quota-state is-${entry.status.kind}`}>
          {entry.status.kind === "unknown" ? "Unknown" : stateLabels[entry.quotaWindow.state!]}
        </span>
        <span class={`gw-quota-value is-${entry.status.kind}`}>{entry.status.label}</span>
      </div>
      <QuotaResetLine resetAt={entry.quotaWindow.resetAt} />
    </div>
  );
}

function QuotaWindowRow({ entry, keyId }: { entry: QuotaWindowEntry; keyId: string }) {
  const { quotaWindow, status } = entry;
  const detail = formatQuotaWindowDetail(quotaWindow);
  return (
    <div class="gw-quota-item" data-state={status.kind} key={keyId}>
      <QuotaTrack
        status={status}
        state={quotaWindow.state}
        label={quotaWindow.name}
        size="detail"
      />
      <div class="gw-quota-item-body">
        <div class="gw-quota-item-head">
          <span class="gw-quota-name">{quotaWindow.name}</span>
          <span class="gw-quota-source">{quotaWindow.source}</span>
          <span class={`gw-quota-state is-${status.kind}`}>
            {status.kind === "unknown" ? "Unknown" : stateLabels[quotaWindow.state!]}
          </span>
          <span class={`gw-quota-value is-${status.kind}`}>{status.label}</span>
        </div>
        {detail ? <p class="gw-quota-detail mono">{detail}</p> : null}
        <QuotaResetLine resetAt={quotaWindow.resetAt} />
      </div>
    </div>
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
      ? (hasKnownLocal ? (hasProviderWindow ? "Provider quota unknown" : "") : (plan.quotaBalance ? "" : "Quota unknown"))
      : "";
  const paired = pairPlanQuotaWindows(plan);
  const hasDual = paired.fiveHour !== null && paired.weekly !== null;

  return (
    <section class="gw-plan-section" aria-label="Quota windows">
      <div class="gw-section-bar">
        <div class="gw-section-title-group">
          <span class="gw-section-label">Quota windows</span>
          <span class="gw-pill">{plan.quotaWindows.length}</span>
        </div>
        {metaLabel ? <span class="gw-pane-meta">{metaLabel}</span> : null}
      </div>
      {plan.quotaBalance || plan.quotaPlanTier ? (
        <div class="gw-quota-summary">
          {plan.quotaBalance ? (
            <span class="gw-quota-summary-item">
              <span class="gw-quota-summary-label">Balance</span>
              <span class="gw-quota-summary-value mono">{plan.quotaBalance}</span>
            </span>
          ) : null}
          {plan.quotaPlanTier ? (
            <span class="gw-quota-summary-item">
              <span class="gw-quota-summary-label">Tier</span>
              <span class="gw-quota-summary-value">{plan.quotaPlanTier}</span>
            </span>
          ) : null}
        </div>
      ) : null}
      {plan.quotaWindows.length === 0
        ? (
          <p class="gw-empty">
            {plan.quotaBalance
              ? "Metered balance reported by provider (no rolling quota windows)."
              : "No quota windows reported."}
          </p>
        )
        : hasDual && paired.fiveHour && paired.weekly ? (
          <div class="gw-quota-list">
            <div class="gw-quota-hero">
              <QuotaTrack
                status={paired.fiveHour.status}
                state={paired.fiveHour.quotaWindow.state}
                label={paired.fiveHour.quotaWindow.name}
                size="detail"
                secondary={{
                  status: paired.weekly.status,
                  state: paired.weekly.quotaWindow.state,
                  label: paired.weekly.quotaWindow.name,
                }}
              />
              <div class="gw-quota-hero-legend">
                <DualQuotaLegendRow role="outer" entry={paired.fiveHour} shortLabel="5h" detail />
                <DualQuotaLegendRow role="inner" entry={paired.weekly} shortLabel="Weekly" detail />
              </div>
            </div>
            {paired.extras.map((entry, index) => (
              <QuotaWindowRow entry={entry} keyId={`extra-${entry.quotaWindow.name}-${index}`} />
            ))}
          </div>
        ) : (
          <div class="gw-quota-list">
            {plan.quotaWindows.map((quotaWindow, index) => (
              <QuotaWindowRow
                entry={{ quotaWindow, status: quotaWindowStatus(plan, quotaWindow) }}
                keyId={`${quotaWindow.name}-${index}`}
              />
            ))}
          </div>
        )}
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
        {plan.quotaCredential ? (
          <p class="gw-plan-info-line">
            <span class="gw-plan-info-label">Quota:</span>
            <span class="gw-plan-key">{plan.quotaCredential}</span>
          </p>
        ) : null}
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
          <h2 class="gw-heading" style={{ display: "inline-flex", alignItems: "center", gap: "8px" }}>
            <PlanIcon plan={plan} size={18} />
            <span>{plan.name}</span>
          </h2>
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

export function GatewayPlans({ data: dataInput, actions, busy: busyInput }: {
  data: MaybeSignal<GatewaySnapshot>;
  actions: GatewayCallbacks;
  busy: MaybeSignal<boolean>;
}) {
  const dataSig = derived(() => unwrap(dataInput));
  const busySig = derived(() => unwrap(busyInput));

  return derived(() => {
    const data = dataSig.value;
    const plansUnavailable = data.plansFreshness === "unknown";
    const plans = plansUnavailable ? [] : (data.plans ?? []);
    const gatewayOff = data.statusFreshness === "fresh" && !data.status.enabled;
    const disabledSig = derived(() => busySig.value || data.plansFreshness !== "fresh" || data.statusFreshness !== "fresh" || gatewayOff);
    const selectedPlanSig = derived(() => plans.find(plan => plan.id === selectedPlanId.value) ?? plans[0] ?? null);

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
              disabled={disabledSig}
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
                const paired = pairPlanQuotaWindows(plan);
                const hasDual = paired.fiveHour !== null && paired.weekly !== null;
                const primary = primaryQuotaWindow(plan);
                const primaryWindow = primary.quotaWindow ?? plan.quotaWindows[0] ?? null;
                const isSelected = derived(() => selectedPlanSig.value?.id === plan.id);
                const alertExtra = hasDual && paired.fiveHour && paired.weekly
                  ? findWorstExtraEntry(paired.fiveHour, paired.weekly, paired.extras)
                  : null;
                const alertTone = alertExtra ? quotaTone(alertExtra.status, alertExtra.quotaWindow.state) : null;
                const extraCount = hasDual
                  ? paired.extras.length - (alertExtra ? 1 : 0)
                  : Math.max(0, plan.quotaWindows.length - (primaryWindow ? 1 : 0));
                return (
                  <button
                    type="button"
                    class={derived(() => `gw-plan-row${isSelected.value ? " is-selected" : ""}`)}
                    aria-pressed={derived(() => (isSelected.value ? "true" : "false"))}
                    key={plan.id}
                    onClick={() => {
                      if (selectedPlanId.value !== plan.id) clearResetPreview();
                      selectedPlanId.value = plan.id;
                    }}
                  >
                    <span class="gw-plan-row-head">
                      <span class="gw-plan-row-name" style={{ display: "inline-flex", alignItems: "center", gap: "6px" }}>
                        <PlanIcon plan={plan} size={16} />
                        <span style={{ minWidth: 0, overflow: "hidden", textOverflow: "ellipsis" }}>{plan.name}</span>
                      </span>
                      <StateBadge state={plan.state} />
                    </span>
                    {hasDual && paired.fiveHour && paired.weekly ? (
                      <span class="gw-plan-row-quota is-dual">
                        <QuotaTrack
                          status={paired.fiveHour.status}
                          state={paired.fiveHour.quotaWindow.state}
                          label={paired.fiveHour.quotaWindow.name}
                          size="list"
                          secondary={{
                            status: paired.weekly.status,
                            state: paired.weekly.quotaWindow.state,
                            label: paired.weekly.quotaWindow.name,
                          }}
                        />
                        <span class="gw-plan-row-pair">
                          <DualQuotaLegendRow role="outer" entry={paired.fiveHour} shortLabel="5h" />
                          <DualQuotaLegendRow role="inner" entry={paired.weekly} shortLabel="Weekly" />
                          {alertExtra && alertTone ? (
                            mapSignal(theme, currentTheme => {
                              const accent = quotaRingColor(alertTone, currentTheme === "dark");
                              return (
                                <span
                                  class={`gw-quota-pair-alert is-${alertTone}`}
                                  data-tone={alertTone}
                                  title={`${alertExtra.quotaWindow.name}: ${alertExtra.status.label}`}
                                >
                                  <span
                                    class="gw-quota-pair-alert-dot"
                                    aria-hidden="true"
                                    style={accent ? { background: accent } : undefined}
                                  />
                                  <span class="gw-quota-pair-alert-name">{alertExtra.quotaWindow.name}</span>
                                  <span
                                    class={`gw-quota-pair-alert-value is-${alertExtra.status.kind}`}
                                    style={accent ? { color: accent } : undefined}
                                  >
                                    {conciseQuotaStatus(alertExtra.status)}
                                  </span>
                                </span>
                              );
                            })
                          ) : null}
                          {extraCount > 0 ? (
                            <span class="gw-plan-row-more">{`+${extraCount} more`}</span>
                          ) : null}
                        </span>
                      </span>
                    ) : !primaryWindow && plan.quotaBalance ? (
                      <span class="gw-plan-row-quota">
                        <span class="gw-plan-row-single">
                          <span class="gw-plan-row-meta is-balance mono">{`Balance · ${plan.quotaBalance}`}</span>
                        </span>
                      </span>
                    ) : (
                      <span class="gw-plan-row-quota">
                        <QuotaTrack
                          status={primary.status}
                          state={primaryWindow?.state}
                          label={primaryWindow?.name}
                          size="list"
                        />
                        <span class="gw-plan-row-single">
                          <span class={`gw-plan-row-meta is-${primary.status.kind}`}>
                            {primaryWindow ? `${primaryWindow.name} · ` : ""}
                            {primary.status.kind === "unknown" && primaryWindow?.note
                              ? primaryWindow.note
                              : primary.status.label}
                          </span>
                          {primaryWindow && primary.status.kind !== "unknown" && formatQuotaWindowDetail(primaryWindow) ? (
                            <span class="gw-plan-row-detail mono">{formatQuotaWindowDetail(primaryWindow)}</span>
                          ) : null}
                          {extraCount > 0 ? (
                            <span class="gw-plan-row-sub">
                              <span class="gw-plan-row-more">{`+${extraCount} more`}</span>
                            </span>
                          ) : null}
                        </span>
                      </span>
                    )}
                    <span class="gw-plan-row-billing">
                      Billing: {plan.billingSummary || "Unspecified"}
                      {plan.quotaBalance && plan.quotaWindows.length > 0 ? ` · Balance: ${plan.quotaBalance}` : ""}
                    </span>
                    {plan.quotaFreshness === "stale" ? (
                      <span class="gw-plan-row-notice">Provider quota is stale</span>
                    ) : null}
                  </button>
                );
              })}
            </div>}
        </aside>
        <section class="gw-plans-detail" aria-label="Plan details">
          {derived(() => {
            const selected = selectedPlanSig.value;
            return selected
              ? <PlanDetail plan={selected} data={data} disabled={disabledSig.value} busy={busySig.value} actions={actions} />
              : <p class="gw-empty">
                {emptyAnswer("Plans", data.plansFreshness, gatewayOff, "~/.crabbro/gateway/plans/")}
              </p>;
          })}
        </section>
      </div>
    );
  });
}
