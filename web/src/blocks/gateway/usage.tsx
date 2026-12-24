import { Icon } from "../workbench-icons";
import { mapSignal } from "meowjsx/signal";
import {
  emptyAnswer,
  type GatewayCallbacks,
  type GatewaySnapshot,
  type UsageBucketView,
  type UsageWindow,
} from "../../gateway-contract";
import { usageWindow } from "../../gateway-store";

const windows: readonly UsageWindow[] = ["1h", "24h", "7d"];
const count = new Intl.NumberFormat();
const percent = new Intl.NumberFormat(undefined, { style: "percent", maximumFractionDigits: 1 });

function nonNegative(value: number): number {
  return Number.isFinite(value) ? Math.max(0, value) : 0;
}

function ShareBar({ share }: { share: number }) {
  return (
    <span class="gw-usage-cell-share">
      <span class="gw-usage-share-bar" aria-hidden="true">
        <span class="gw-usage-share-fill" style={{ width: `${Math.round(share * 1000) / 10}%` }} />
      </span>
      <span class="gw-usage-share-pct">{percent.format(share)}</span>
    </span>
  );
}

function UsageTotals({ totals }: { totals: UsageBucketView }) {
  return (
    <dl class="gw-usage-totals" aria-label="Usage totals">
      <div class="gw-usage-total"><dt>Requests</dt><dd>{count.format(nonNegative(totals.requests))}</dd></div>
      <div class="gw-usage-total"><dt>Retries</dt><dd>{count.format(nonNegative(totals.retries ?? 0))}</dd></div>
      <div class="gw-usage-total"><dt>Errors</dt><dd class={totals.errors > 0 ? "is-error" : undefined}>{count.format(nonNegative(totals.errors))}</dd></div>
      <div class="gw-usage-total"><dt>Tokens</dt><dd>{count.format(nonNegative(totals.totalTokens))}</dd></div>
      <div class="gw-usage-total"><dt>Cache hit rate</dt><dd>{totals.totalTokens > 0 ? percent.format(totals.cacheHitRatio ?? 0) : "—"}</dd></div>
    </dl>
  );
}

function UsageNotices({ data, selected }: { data: GatewaySnapshot; selected: UsageWindow }) {
  const window = data.usage?.window;
  const gatewayOff = data.statusFreshness === "fresh" && !data.status.enabled;
  const notes: { text: string; stale?: boolean }[] = [];

  if (window && window !== selected) {
    notes.push({ text: `Showing the ${window} answer · ${selected} selected` });
  }
  if (data.usageFreshness === "stale") {
    notes.push({ text: "Last successful answer · latest refresh failed", stale: true });
  } else if (data.usageFreshness === "unknown") {
    notes.push({ text: "Usage is unavailable until crabbrod answers." });
  } else if (gatewayOff) {
    notes.push({ text: "The gateway is off. Crabbrod returns empty usage in this state." });
  }

  if (notes.length === 0) return null;
  return (
    <div class="gw-usage-notices">
      {notes.map(note => (
        <p class={`gw-usage-notice${note.stale ? " is-stale" : ""}`} key={note.text}>{note.text}</p>
      ))}
    </div>
  );
}

export function GatewayUsage({ data, actions, busy }: {
  data: GatewaySnapshot;
  actions: GatewayCallbacks;
  busy: boolean;
}) {
  return mapSignal(usageWindow, selected => {
    const usage = data.usage;
    const window = usage?.window || "";
    const buckets = usage?.buckets ?? [];
    const tokenTotal = buckets.reduce((sum, bucket) => sum + nonNegative(bucket.totalTokens), 0);
    const requestTotal = buckets.reduce((sum, bucket) => sum + nonNegative(bucket.requests), 0);
    const shareBasis = tokenTotal > 0 ? "tokens" : "requests";
    const shareTotal = tokenTotal > 0 ? tokenTotal : requestTotal;
    const gatewayOff = data.statusFreshness === "fresh" && !data.status.enabled;

    return (
      <div class="gw-usage">
        <div class="gw-section-bar gw-usage-bar">
          <div class="gw-section-title-group">
            <Icon name="chart" />
            <span class="gw-section-label">Usage</span>
            <span class="gw-pill">{window || "range unconfirmed"}</span>
          </div>
          <div class="gw-usage-windows" role="group" aria-label="Usage window">
            {windows.map(range => (
              <button
                type="button"
                class={`gw-usage-window${selected === range ? " is-selected" : ""}`}
                aria-pressed={selected === range ? "true" : "false"}
                disabled={busy}
                key={range}
                onClick={() => {
                  if (range === usageWindow.value) return;
                  usageWindow.value = range;
                  void actions.onRefresh();
                }}
              >{range}</button>
            ))}
          </div>
        </div>

        <UsageNotices data={data} selected={selected} />

        {window ? <UsageTotals totals={usage.totals} /> : null}

        <section class="gw-card gw-usage-breakdown" aria-label="Usage by plan and model">
          <div class="gw-section-bar">
            <div class="gw-section-title-group">
              <span class="gw-section-label">Plan &amp; model breakdown</span>
              <span class="gw-pill">{buckets.length}</span>
            </div>
            <span class="gw-pane-meta">Share of {shareBasis}</span>
          </div>
          {buckets.length === 0
            ? <p class="gw-empty">{emptyAnswer("Usage buckets", data.usageFreshness, gatewayOff)}</p>
            : <div class="gw-usage-table-wrap">
              <table class="gw-usage-table">
                <thead>
                  <tr>
                    <th scope="col" class="gw-usage-col-plan">Plan</th>
                    <th scope="col" class="gw-usage-col-model">Model</th>
                    <th scope="col" class="gw-usage-col-num">Requests</th>
                    <th scope="col" class="gw-usage-col-num">Errors</th>
                    <th scope="col" class="gw-usage-col-num">Tokens</th>
                    <th scope="col" class="gw-usage-col-share">Share</th>
                  </tr>
                </thead>
                <tbody>
                  {buckets.map((bucket, index) => {
                    const shareValue = shareTotal > 0
                      ? nonNegative(shareBasis === "tokens" ? bucket.totalTokens : bucket.requests) / shareTotal
                      : 0;
                    const share = Math.min(1, shareValue);
                    return (
                      <tr key={`${bucket.plan}-${bucket.model}-${index}`}>
                        <td class="gw-usage-cell-plan"><span class="gw-usage-truncate" title={bucket.plan}>{bucket.plan}</span></td>
                        <td class="gw-usage-cell-model"><code class="gw-usage-truncate is-mono" title={bucket.model}>{bucket.model}</code></td>
                        <td class="gw-usage-cell-num">{count.format(nonNegative(bucket.requests))}</td>
                        <td class="gw-usage-cell-num">{count.format(nonNegative(bucket.errors))}</td>
                        <td class="gw-usage-cell-num">{count.format(nonNegative(bucket.totalTokens))}</td>
                        <td class="gw-usage-col-share"><ShareBar share={share} /></td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>}
        </section>
      </div>
    );
  });
}
