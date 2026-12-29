import { keyed } from "meowjsx";
import { derived, mapSignal, signal, type ReadableSignal } from "meowjsx/signal";
import { searchQuery, selectedRequestId, snapshot, activeView, type Request } from "../data";
import {
  getRequest,
  recordingState,
  replayRequest,
  startRecording,
  stopRecording,
  type RecordingState,
  type RequestDetail,
} from "../bridge";
import { buildInvestigationDraft, duration, seconds, trafficFromRequest, type Traffic } from "../traffic";
import { Icon } from "./workbench-icons";

export type FilterKey = "all" | "proxy" | "gateway" | "offload";

const FILTER_META: Record<FilterKey, { icon: string; label: string; origin: string }> = {
  all: { icon: "list", label: "All traffic", origin: "Proxy :23880 · Gateway :23881" },
  proxy: { icon: "route", label: "Proxy", origin: "Proxy :23880" },
  gateway: { icon: "server", label: "Gateway", origin: "Gateway :23881" },
  offload: { icon: "route", label: "Offload", origin: "Offload · :23880 → :23881" },
};

const ariaBool = (value: boolean): "true" | "false" => (value ? "true" : "false");

export const activeFilter = signal<FilterKey>("all");
export const recordingSignal = signal<RecordingState | undefined>(undefined);
export const referenceRecordingSignal = signal(true);
export const recordingBusy = signal(false);
export const recordingErrorSignal = signal("");
const detail = signal<{ id: string; value?: RequestDetail; error?: string }>({ id: "" });
export const askOpenSignal = signal(false);
const copyState = signal<"idle" | "copied" | "fallback">("idle");
const copyStatus = signal("");
export const inspectionOpen = signal(false);
const inspectionTab = signal("Overview");
const inspectionFullPayload = signal(false);
const MAX_INSPECTION_PREVIEW_CHARS = 120_000;
const formattedDetailCache = new WeakMap<RequestDetail, Map<string, string>>();
interface ReplayOutcome {
  requestId: string;
  selectionRevision: number;
  message: string;
}

export const searchOpenSignal = signal(false);
const selectionRevision = signal(0);
const replayOutcome = signal<ReplayOutcome | null>(null);
const pendingReplayOps = signal<ReadonlyMap<string, number>>(new Map());

const referenceMode = signal(false);
const referenceData = signal<Traffic[] | undefined>(undefined);

export function isReferenceMode(
  search = typeof location !== "undefined" ? location.search : "",
  dev = Boolean(import.meta.env.DEV),
): boolean {
  return referenceMode.value || (dev && new URLSearchParams(search).has("reference"));
}

export function setReferenceMode(items: Traffic[] | undefined) {
  referenceMode.value = items !== undefined;
  referenceData.value = items;
  if (items !== undefined) {
    referenceRecordingSignal.value = true;
    recordingErrorSignal.value = "";
    if (items.length && !items.some(item => item.id === selectedRequestId.value)) {
      selectedRequestId.value = items[0].id;
    }
  }
}

if (import.meta.env.DEV && typeof location !== "undefined" && new URLSearchParams(location.search).has("reference")) {
  referenceMode.value = true;
  void import("../reference-data").then(m => {
    referenceData.value = m.default;
  });
}

interface CachedTrafficRow {
  sig: string;
  traffic: Traffic;
}

let trafficRowCache = new Map<string, CachedTrafficRow>();
let previousLiveRows: Traffic[] = [];
let previousVisibleRows: Traffic[] = [];
let cachedDetailedTraffic: {
  id: string;
  sig: string;
  detailRef: RequestDetail;
  traffic: Traffic;
} | null = null;

function requestSummarySignature(r: Request): string {
  const offload = r.offloadAttempts?.length
    ? r.offloadAttempts.map(a => `${a.ruleId ?? ""}:${a.outcome ?? ""}`).join(",")
    : "";
  const attempts = r.gatewayTrace?.attempts?.length
    ? r.gatewayTrace.attempts
        .map(a => `${a.plan}:${a.model ?? ""}:${a.status ?? ""}:${a.latencyMs ?? ""}:${a.errorKind ?? ""}`)
        .join(",")
    : "";
  return [
    r.id,
    r.method,
    r.url,
    r.status,
    r.startedAt,
    r.durationMs,
    r.kind,
    r.sourceId ?? "",
    r.clientId ?? "",
    r.clientName ?? "",
    r.clientVersion ?? "",
    r.gatewayRoute ?? "",
    r.gatewayPlan ?? "",
    r.gatewayModel ?? "",
    r.gatewayTrace?.routeId ?? "",
    r.gatewayTrace?.chosenPlan ?? "",
    r.gatewayTrace?.chosenModel ?? "",
    offload,
    attempts,
  ].join("\u001f");
}

function buildLiveRows(items: readonly Request[]): Traffic[] {
  const nextCache = new Map<string, CachedTrafficRow>();
  const ordered: Traffic[] = [];
  // Iterate from newest to oldest so ties preserve reverse chronological ASC order.
  for (let i = items.length - 1; i >= 0; i -= 1) {
    const req = items[i];
    if (nextCache.has(req.id)) continue;
    const sig = requestSummarySignature(req);
    const cached = trafficRowCache.get(req.id);
    const traffic = cached && cached.sig === sig ? cached.traffic : trafficFromRequest(req);
    nextCache.set(req.id, { sig, traffic });
    ordered.push(traffic);
  }
  trafficRowCache = nextCache;

  ordered.sort((a, b) => {
    const aTime = a.timestamp;
    const bTime = b.timestamp;
    const aValid = aTime !== undefined && Number.isFinite(aTime);
    const bValid = bTime !== undefined && Number.isFinite(bTime);
    if (aValid && bValid && bTime !== aTime) return bTime - aTime;
    return 0;
  });

  if (
    ordered.length === previousLiveRows.length &&
    ordered.every((item, index) => Object.is(item, previousLiveRows[index]))
  ) {
    return previousLiveRows;
  }
  previousLiveRows = ordered;
  return ordered;
}

function getDetailedTraffic(original: Request, detailValue: RequestDetail): Traffic {
  const sig = requestSummarySignature(original);
  if (
    cachedDetailedTraffic &&
    cachedDetailedTraffic.id === original.id &&
    cachedDetailedTraffic.sig === sig &&
    cachedDetailedTraffic.detailRef === detailValue
  ) {
    return cachedDetailedTraffic.traffic;
  }
  const traffic = trafficFromRequest(original, detailValue);
  cachedDetailedTraffic = {
    id: original.id,
    sig,
    detailRef: detailValue,
    traffic,
  };
  return traffic;
}

const rows = derived<Traffic[]>(() => {
  if (referenceMode.value) return referenceData.value ?? [];
  return buildLiveRows(snapshot.value.requests);
});

export function matchesTrafficFilter(r: Traffic, filter: FilterKey, query: string): boolean {
  const sourceMatch =
    filter === "all" ||
    (filter === "proxy" ? r.proxy : filter === "gateway" ? r.gateway : r.offload);
  if (!sourceMatch) return false;
  const q = query.trim().toLowerCase();
  if (!q) return true;
  return [r.method, r.path, r.client, r.finalCode, r.id].join(" ").toLowerCase().includes(q);
}

export const visibleRows = derived<Traffic[]>(() => {
  const filter = activeFilter.value;
  const query = searchQuery.value;
  const next = rows.value.filter(r => matchesTrafficFilter(r, filter, query));
  if (
    next.length === previousVisibleRows.length &&
    next.every((item, index) => Object.is(item, previousVisibleRows[index]))
  ) {
    return previousVisibleRows;
  }
  previousVisibleRows = next;
  return next;
});

const hasVisibleRows = derived(() => visibleRows.value.length > 0);
const isConnected = derived(() => snapshot.value.connected);
const isConnectedOrReference = derived(() => snapshot.value.connected || isReferenceMode());

export const selectedRow = derived<Traffic | undefined>(
  () => visibleRows.value.find(r => r.id === selectedRequestId.value) ?? visibleRows.value[0],
);

const selectedId = derived(() => selectedRow.value?.id ?? "");
const selectedTime = derived(() => selectedRow.value?.time ?? "—");

const visibleReplayResult = derived(() => {
  const outcome = replayOutcome.value;
  if (!outcome) return "";
  if (outcome.requestId !== selectedId.value) return "";
  if (outcome.selectionRevision !== selectionRevision.value) return "";
  return outcome.message;
});

export const effectiveRecording = derived<RecordingState | undefined>(() =>
  referenceMode.value
    ? { recording: referenceRecordingSignal.value, id: "reference" }
    : recordingSignal.value,
);

let activeSelectionId = "";
let detailRevision = 0;
let recordingRevision = 0;
let replayOpRevision = 0;
let copyTimer: ReturnType<typeof setTimeout> | undefined;
let copyBusy = false;

function resetCopy() {
  if (copyTimer !== undefined) {
    clearTimeout(copyTimer);
    copyTimer = undefined;
  }
  copyState.value = "idle";
  copyStatus.value = "";
}

function noteSelectionChange(nextId: string): boolean {
  if (nextId === activeSelectionId) return false;
  activeSelectionId = nextId;
  selectionRevision.value += 1;
  replayOutcome.value = null;
  inspectionOpen.value = false;
  inspectionFullPayload.value = false;
  return true;
}

export async function selectRequest(id: string) {
  const selectionChanged = noteSelectionChange(id);
  const changed = selectionChanged || detail.value.id !== id;
  selectedRequestId.value = id;
  if (changed) {
    resetCopy();
    replayOutcome.value = null;
  }
  if (!changed && detail.value.value) return;
  detail.value = { id };
  const current = ++detailRevision;
  if (!snapshot.value.connected || isReferenceMode()) return;
  try {
    const value = await getRequest(id);
    if (current === detailRevision) detail.value = { id, value };
  } catch {
    if (current === detailRevision) detail.value = { id, error: "Request detail unavailable." };
  }
}

export async function replaySelectedRequest(requestId: string) {
  if (!snapshot.value.connected || isReferenceMode()) return;
  const currentSelected = selectedId.value;
  if (currentSelected) noteSelectionChange(currentSelected);
  if (!requestId || selectedId.value !== requestId) return;
  if (pendingReplayOps.value.has(requestId)) return;

  const startedRevision = selectionRevision.value;
  const op = ++replayOpRevision;
  const nextPending = new Map(pendingReplayOps.value);
  nextPending.set(requestId, op);
  pendingReplayOps.value = nextPending;
  replayOutcome.value = null;

  try {
    const result = await replayRequest(requestId);
    if (selectedId.value === requestId && selectionRevision.value === startedRevision) {
      replayOutcome.value = {
        requestId,
        selectionRevision: startedRevision,
        message: JSON.stringify(result, null, 2) ?? "",
      };
    }
  } catch {
    if (selectedId.value === requestId && selectionRevision.value === startedRevision) {
      replayOutcome.value = {
        requestId,
        selectionRevision: startedRevision,
        message: "Replay failed.",
      };
    }
  } finally {
    if (pendingReplayOps.value.get(requestId) === op) {
      const updatedPending = new Map(pendingReplayOps.value);
      updatedPending.delete(requestId);
      pendingReplayOps.value = updatedPending;
    }
  }
}

selectedId.subscribe(id => {
  if (id) {
    if (id !== activeSelectionId || detail.value.id !== id) void selectRequest(id);
  } else {
    noteSelectionChange("");
  }
});

export function setFilter(next: FilterKey) {
  activeFilter.value = next;
  const shown = visibleRows.value;
  if (shown.length && !shown.some(r => r.id === selectedRequestId.value)) {
    void selectRequest(shown[0].id);
  } else if (!shown.length) {
    noteSelectionChange("");
  }
}

export function openSearch() {
  searchOpenSignal.value = true;
  if (typeof requestAnimationFrame === "function" && typeof document !== "undefined") {
    requestAnimationFrame(() => {
      document.getElementById("pearl-search-input")?.focus();
    });
  }
}

export function nextSelectedId(items: readonly Traffic[], currentId: string, key: string): string | undefined {
  if (!items.length) return undefined;
  const index = items.findIndex(r => r.id === currentId);
  const current = index >= 0 ? index : 0;
  if (key === "ArrowDown") return items[Math.min(items.length - 1, current + 1)].id;
  if (key === "ArrowUp") return items[Math.max(0, current - 1)].id;
  if (key === "Home") return items[0].id;
  if (key === "End") return items[items.length - 1].id;
  return undefined;
}

export function handleListKeyDown(e: Pick<KeyboardEvent, "key" | "preventDefault">): string | undefined {
  if (e.key !== "ArrowDown" && e.key !== "ArrowUp" && e.key !== "Home" && e.key !== "End") {
    return undefined;
  }
  const shown = visibleRows.value;
  if (!shown.length) return undefined;
  e.preventDefault();
  const nextId = nextSelectedId(shown, selectedId.value, e.key);
  if (!nextId) return undefined;
  if (nextId !== selectedId.value) {
    void selectRequest(nextId);
  }
  if (typeof requestAnimationFrame === "function" && typeof document !== "undefined") {
    requestAnimationFrame(() => {
      const el = document.querySelector<HTMLElement>(".traffic-row.is-selected");
      el?.focus({ preventScroll: true });
      el?.scrollIntoView({ block: "nearest" });
    });
  }
  return nextId;
}

export async function refreshRecording() {
  if (isReferenceMode() || recordingBusy.value) return;
  const rev = ++recordingRevision;
  try {
    const current = await recordingState();
    if (rev !== recordingRevision || isReferenceMode()) return;
    const prev = recordingSignal.value;
    if (!prev || prev.recording !== current.recording || prev.id !== current.id) {
      recordingSignal.value = current;
    }
    if (recordingErrorSignal.value !== "") {
      recordingErrorSignal.value = "";
    }
  } catch {
    if (rev !== recordingRevision || isReferenceMode()) return;
    if (recordingSignal.value !== undefined) {
      recordingSignal.value = undefined;
    }
    if (recordingErrorSignal.value !== "Recording state unavailable") {
      recordingErrorSignal.value = "Recording state unavailable";
    }
  }
}

export async function toggleRecording() {
  if (isReferenceMode()) {
    referenceRecordingSignal.value = !referenceRecordingSignal.value;
    return;
  }
  if (recordingBusy.value) return;
  const displayed = recordingSignal.value;
  if (!displayed) return;
  recordingBusy.value = true;
  recordingErrorSignal.value = "";
  const rev = ++recordingRevision;
  try {
    // Only stop the exact recording ID currently displayed on screen; never fetch a fresh ID first.
    const next = displayed.recording ? await stopRecording(displayed.id) : await startRecording();
    if (rev === recordingRevision) {
      recordingSignal.value = next;
    }
  } catch {
    if (rev === recordingRevision) {
      recordingErrorSignal.value = displayed.recording
        ? "Could not stop recording"
        : "Could not start recording";
    }
  } finally {
    recordingBusy.value = false;
  }
}

export function resetWorkbenchState() {
  activeFilter.value = "all";
  searchQuery.value = "";
  selectedRequestId.value = "";
  searchOpenSignal.value = false;
  askOpenSignal.value = false;
  inspectionOpen.value = false;
  inspectionTab.value = "Overview";
  inspectionFullPayload.value = false;
  recordingSignal.value = undefined;
  referenceRecordingSignal.value = true;
  recordingBusy.value = false;
  recordingErrorSignal.value = "";
  detail.value = { id: "" };
  activeSelectionId = "";
  selectionRevision.value += 1;
  replayOutcome.value = null;
  pendingReplayOps.value = new Map();
  referenceMode.value = false;
  referenceData.value = undefined;
  trafficRowCache = new Map();
  previousLiveRows = [];
  previousVisibleRows = [];
  cachedDetailedTraffic = null;
  previousRailTicks = [];
  previousRailItems = [];
  previousRailItemMap = new Map();
  detailRevision += 1;
  recordingRevision += 1;
  resetCopy();
}

export function handleSearchKeyDown(event: KeyboardEvent) {
  if (activeView.value !== "requests") return;
  if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === "f") {
    event.preventDefault();
    openSearch();
    return;
  }
  if (event.key === "Escape" && searchOpenSignal.value) {
    event.preventDefault();
    if (searchQuery.value) {
      searchQuery.value = "";
    } else {
      searchOpenSignal.value = false;
    }
    return;
  }
  const target = event.target as HTMLElement | null;
  const tag = target?.tagName;
  if (tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT" || target?.isContentEditable) {
    return;
  }
  if (event.key === "/" && !event.metaKey && !event.ctrlKey && !event.altKey) {
    event.preventDefault();
    openSearch();
  }
}

function sourceLabel(r: Traffic): string {
  return r.source ? r.source[0].toUpperCase() + r.source.slice(1) : "Unknown";
}

function legacyCopy(text: string): boolean {
  if (typeof document === "undefined" || typeof document.execCommand !== "function") return false;
  const area = document.createElement("textarea");
  area.value = text;
  area.setAttribute("readonly", "");
  area.setAttribute("aria-hidden", "true");
  area.style.position = "fixed";
  area.style.top = "0";
  area.style.left = "-9999px";
  area.style.opacity = "0";
  document.body.appendChild(area);
  let copied = false;
  try {
    area.focus();
    area.select();
    area.setSelectionRange(0, area.value.length);
    copied = document.execCommand("copy");
  } catch {
    copied = false;
  }
  area.remove();
  return copied;
}

function selectDraftText() {
  if (typeof document === "undefined" || typeof window === "undefined") return;
  const draftEl = document.getElementById("pearl-ask-draft");
  if (!draftEl || typeof document.createRange !== "function") return;
  try {
    const range = document.createRange();
    range.selectNodeContents(draftEl);
    const selection = window.getSelection();
    selection?.removeAllRanges();
    selection?.addRange(range);
  } catch {
    // Selection fallback is best-effort only.
  }
}

async function handleCopyDraft(r: Traffic) {
  if (copyBusy) return;
  const targetId = r.id;
  const text = buildInvestigationDraft(r);
  let ok = false;
  copyBusy = true;
  try {
    if (typeof navigator !== "undefined" && navigator.clipboard && typeof navigator.clipboard.writeText === "function") {
      await navigator.clipboard.writeText(text);
      ok = true;
    }
  } catch {
    ok = false;
  }
  if (!ok) ok = legacyCopy(text);
  if (!ok) selectDraftText();
  copyBusy = false;
  if (selectedId.value !== targetId || !askOpenSignal.value) return;
  if (copyTimer !== undefined) clearTimeout(copyTimer);
  if (ok) {
    copyState.value = "copied";
    copyStatus.value = "Investigation draft copied to the clipboard.";
    copyTimer = setTimeout(resetCopy, 1800);
  } else {
    copyState.value = "fallback";
    copyStatus.value = "Clipboard is unavailable. Draft selected — press Cmd+C to copy.";
    copyTimer = setTimeout(resetCopy, 3200);
  }
}

function parseClockMs(r: Traffic): number {
  if (r.timestamp !== undefined) return r.timestamp;
  const parts = r.time.split(":");
  if (parts.length !== 3) return Number.NaN;
  const [h, m, s] = parts.map(Number);
  if (![h, m, s].every(Number.isFinite)) return Number.NaN;
  return (h * 3600 + m * 60 + s) * 1000;
}

interface RailItem {
  readonly id: string;
  readonly left: string;
  readonly tone: string;
  readonly time: string;
  readonly client: string;
  readonly path: string;
  readonly finalCode: number;
  readonly proxy: boolean;
  readonly gateway: boolean;
}

const RAIL_RATIOS = [0.125, 0.375, 0.625, 0.875] as const;
let previousRailTicks: readonly string[] = [];
let previousRailItems: readonly RailItem[] = [];
let previousRailItemMap = new Map<string, RailItem>();

function sameRailItem(a: RailItem, b: RailItem): boolean {
  return (
    a.id === b.id &&
    a.left === b.left &&
    a.tone === b.tone &&
    a.time === b.time &&
    a.client === b.client &&
    a.path === b.path &&
    a.finalCode === b.finalCode &&
    a.proxy === b.proxy &&
    a.gateway === b.gateway
  );
}

const railModel = derived(() => {
  const source = visibleRows.value;
  const timed: { row: Traffic; ms: number }[] = [];
  let maxMs = Number.NEGATIVE_INFINITY;
  let minMs = Number.POSITIVE_INFINITY;
  for (const row of source) {
    const ms = parseClockMs(row);
    if (!Number.isFinite(ms)) continue;
    timed.push({ row, ms });
    if (ms > maxMs) maxMs = ms;
    if (ms < minMs) minMs = ms;
  }

  const end = timed.length ? Math.ceil(maxMs / 30_000) * 30_000 : 0;
  const start = timed.length ? Math.min(end - 240_000, minMs) : end - 240_000;
  const span = Math.max(end - start, 1);
  const formatTick = (t: number) =>
    new Date(t).toLocaleTimeString("en-GB", {
      hour: "2-digit",
      minute: "2-digit",
      ...(end < 86_400_000 ? { timeZone: "UTC" } : {}),
    });

  const nextTicks = RAIL_RATIOS.map(ratio => (timed.length ? formatTick(start + span * ratio) : "—"));
  const ticks =
    nextTicks.length === previousRailTicks.length &&
    nextTicks.every((t, i) => t === previousRailTicks[i])
      ? previousRailTicks
      : (previousRailTicks = nextTicks);

  const nextItemMap = new Map<string, RailItem>();
  const nextItems: RailItem[] = [];
  for (const { row, ms } of timed) {
    const candidate: RailItem = {
      id: row.id,
      left: `${((ms - start) / span) * 100}%`,
      tone: row.tone,
      time: row.time,
      client: row.client,
      path: row.path,
      finalCode: row.finalCode,
      proxy: row.proxy,
      gateway: row.gateway,
    };
    const prev = previousRailItemMap.get(row.id);
    const stable = prev && sameRailItem(prev, candidate) ? prev : candidate;
    nextItemMap.set(row.id, stable);
    nextItems.push(stable);
  }
  previousRailItemMap = nextItemMap;

  const items =
    nextItems.length === previousRailItems.length &&
    nextItems.every((item, i) => Object.is(item, previousRailItems[i]))
      ? previousRailItems
      : (previousRailItems = nextItems);

  return { ticks, items };
});

const railTicks = derived(() => railModel.value.ticks);
const railItems = derived(() => railModel.value.items);

function RailImpulse({ item }: { item: ReadableSignal<RailItem> }) {
  const id = item.value.id;
  const isSelected = derived(() => selectedId.value === id);
  const lanes = derived(() => {
    const current = item.value;
    return `${current.proxy ? "1" : "0"}${current.gateway ? "1" : "0"}`;
  });

  return (
    <button
      type="button"
      class={mapSignal(item, current => (current.tone === "error" ? "impulse error" : "impulse"))}
      style={{ left: mapSignal(item, current => current.left) }}
      title={mapSignal(item, current => `${current.time} · ${current.client} · ${current.finalCode}`)}
      aria-label={mapSignal(item, current => `${current.time} ${current.client} ${current.path}`)}
      aria-pressed={mapSignal(isSelected, ariaBool)}
      onClick={() => {
        void selectRequest(id);
        requestAnimationFrame(() => {
          const row = document.querySelector<HTMLElement>(".traffic-row.is-selected");
          row?.focus({ preventScroll: true });
          row?.scrollIntoView({ block: "nearest" });
        });
      }}
    >
      {mapSignal(lanes, flags => (
        <>
          {flags[0] === "1" && <i />}
          {flags[1] === "1" && <i class="g" />}
        </>
      ))}
    </button>
  );
}

function Rail() {
  return (
    <div class="ruler" aria-label="Request timeline">
      <div class="lane-names">
        <span>Selected</span>
        <span class="mono" id="cb-time">
          {selectedTime}
        </span>
        <span>Proxy</span>
        <small>:23880</small>
        <span>Gateway</span>
        <small>:23881</small>
      </div>
      <div class="scale">
        <div class="ticks">
          {mapSignal(railTicks, ticks => ticks.map(tick => <span>{tick}</span>))}
        </div>
        <div id="cb-events">
          {keyed(railItems, item => item.id, item => <RailImpulse item={item} />)}
        </div>
      </div>
    </div>
  );
}

interface TimelineNode {
  name: string;
  detail: string;
  kind: "infra" | "ok" | "fail";
  meta: string;
}

export function buildTimelineNodes(r: Traffic): TimelineNode[] {
  const nodes: TimelineNode[] = [];
  if (r.proxy) {
    nodes.push({
      name: "Proxy :23880",
      detail: r.proxyDetail ?? r.client,
      kind: "infra",
      meta: "",
    });
  }
  if (r.offload) {
    nodes.push({
      name: "Offload",
      detail: r.offloadDetail ?? "",
      kind: "infra",
      meta: "",
    });
  }
  if (r.gateway) {
    nodes.push({
      name: "Gateway :23881",
      detail: r.gatewayDetail ?? (r.route ? `Route ${r.route}` : ""),
      kind: "infra",
      meta: "",
    });
  }
  for (const hop of r.hops) {
    nodes.push({
      name: hop.name,
      detail: hop.detail,
      kind: hop.ok ? "ok" : "fail",
      meta: [hop.code, duration(hop.ms)].filter(Boolean).join(" · "),
    });
  }
  return nodes;
}

function formatInspectionPayload(value: RequestDetail, tab: string): string {
  let perDetail = formattedDetailCache.get(value);
  if (!perDetail) {
    perDetail = new Map();
    formattedDetailCache.set(value, perDetail);
  }
  const cached = perDetail.get(tab);
  if (cached !== undefined) return cached;

  const payload =
    tab === "Headers"
      ? {
          request: value.request.requestHeaders,
          response: value.request.responseHeaders,
          headers: value.headers,
        }
      : tab === "Body"
        ? { request: value.body, response: value.responseBody }
        : tab === "Gateway trace"
          ? value.request.gateway
          : value.request;
  const formatted = JSON.stringify(payload, null, 2) ?? "Unavailable";
  perDetail.set(tab, formatted);
  return formatted;
}

function InspectorHead({ r }: { r: Traffic }) {
  return (
    <div class="detail-head">
      <div class="detail-heading">
        <h2 class="detail-title" id="pearl-detail-title">
          {r.method} {r.path}
        </h2>
        <div class="detail-meta">
          <code id="pearl-detail-id">{r.id}</code>
          <span class="meta-sep" aria-hidden="true">
            ·
          </span>
          <span id="pearl-detail-client">{r.client}</span>
          <span class="meta-sep" aria-hidden="true">
            ·
          </span>
          <span id="pearl-detail-time" class="mono">
            {r.time}
          </span>
        </div>
      </div>
      <div class={`detail-verdict ${r.tone === "error" ? "is-error" : "is-good"}`} id="pearl-detail-verdict">
        <span class="verdict-dot" aria-hidden="true" />
        <span id="pearl-detail-verdict-text">{r.verdict}</span>
        <span class="verdict-code" id="pearl-detail-code">
          {r.finalCode || "—"}
        </span>
      </div>
    </div>
  );
}

function InspectorOverview({ r }: { r: Traffic }) {
  const nodes = buildTimelineNodes(r);
  const attemptsLabel = `${r.hops.length} ${r.hops.length === 1 ? "attempt" : "attempts"}`;
  const waterfallAria = r.hops.length
    ? `${r.hops.map(h => `${h.name} ${h.code ?? ""} took ${duration(h.ms)}`).join(", then ")}. Total ${seconds(r.totalMs)}.`
    : `Total ${seconds(r.totalMs)}.`;

  return (
    <>
      <section class="hero" aria-label="Latency summary">
        <div class="hero-total">
          <div class="section-label">Total latency</div>
          <div class="hero-readout">
            <span class="hero-value" id="pearl-hero-value">
              {(r.totalMs / 1000).toFixed(2)}
            </span>
            <span class="hero-unit">s</span>
          </div>
          <div class="hero-note" id="pearl-hero-note">
            {r.heroNote}
          </div>
        </div>

        <figure class="waterfall" id="pearl-waterfall" aria-label="Timing waterfall">
          <figcaption class="wf-head">
            <span class="section-label">Timing waterfall</span>
            <span class="wf-total" id="pearl-wf-total">
              {`0 → ${seconds(r.totalMs)}`}
            </span>
          </figcaption>
          <div class="wf-track" id="pearl-wf-track" role="img" aria-label={waterfallAria}>
            {r.hops
              .filter(h => h.ms !== undefined)
              .map(h => (
                <span class={`wf-seg ${h.ok ? "is-ok" : "is-fail"}`} style={{ flex: `${h.ms} 1 0` }} />
              ))}
          </div>
          <div class="wf-axis" aria-hidden="true">
            <span>0 ms</span>
            <span>{seconds(r.totalMs)}</span>
          </div>
          <div class="wf-legend" id="pearl-wf-legend">
            {r.hops.length ? (
              r.hops.map(h => (
                <span class="wf-key">
                  <span class={`wf-swatch ${h.ok ? "is-ok" : "is-fail"}`} aria-hidden="true" />
                  <span class="wf-key-name">
                    {[h.name, h.code].filter(Boolean).join(" ")}
                  </span>
                  <span class="wf-key-ms">{duration(h.ms)}</span>
                </span>
              ))
            ) : (
              <span class="section-meta">No attempt timing reported</span>
            )}
          </div>
        </figure>
      </section>

      <section class="timeline-section" aria-labelledby="pearl-timeline-label">
        <div class="section-head">
          <h3 class="section-label" id="pearl-timeline-label">
            Execution timeline
          </h3>
          <span class="section-meta" id="pearl-timeline-meta">
            {nodes.length} nodes · {attemptsLabel}
          </span>
        </div>
        <ol class="timeline" id="pearl-timeline">
          {nodes.map(node => (
            <li class={`tl-node is-${node.kind}`}>
              <span class="tl-mark" aria-hidden="true" />
              <span class="tl-name">{node.name}</span>
              <span class="tl-detail" title={node.detail}>
                {node.detail}
              </span>
              {node.meta ? <span class="tl-meta">{node.meta}</span> : null}
            </li>
          ))}
        </ol>
      </section>

      <section class="evidence-section" aria-labelledby="pearl-evidence-label">
        <div class="section-head">
          <h3 class="section-label" id="pearl-evidence-label">
            Evidence
          </h3>
          {r.evidenceMeta ? <span class="section-meta">{r.evidenceMeta}</span> : null}
        </div>
        <dl class="evidence" id="pearl-evidence">
          <div class="ev-row">
            <dt>Summary</dt>
            <dd>{r.summary}</dd>
          </div>
          <div class={`ev-row${r.error ? " is-error-row" : ""}`}>
            <dt>Error</dt>
            <dd class={r.error ? "ev-error" : "ev-none"}>{r.error ?? r.noErrorText ?? "No error reported"}</dd>
          </div>
          <div class="ev-row">
            <dt>Metadata</dt>
            <dd>
              <div class="ev-headers">
                {r.headers.map(header => (
                  <span class="ev-pair">
                    <span class="ev-key">{header.k}</span>
                    <span class="ev-colon">:</span>
                    <span class="ev-val">{header.v}</span>
                  </span>
                ))}
              </div>
            </dd>
          </div>
        </dl>
      </section>
    </>
  );
}

function CapturedDetail({ requestId }: { requestId: string }) {
  const replayDisabled = derived(() => !isConnected.value || pendingReplayOps.value.has(requestId));
  const detailForRequest = derived(() => {
    const d = detail.value;
    return d.id === requestId ? d : undefined;
  });
  const openBodyState = derived(() => {
    if (!inspectionOpen.value) return { open: false as const };
    const d = detailForRequest.value;
    if (!d) return { open: true as const, kind: "unavailable" as const };
    if (d.error) return { open: true as const, kind: "error" as const, error: d.error };
    if (!d.value) return { open: true as const, kind: "unavailable" as const };
    const tab = inspectionTab.value;
    const fullText = formatInspectionPayload(d.value, tab);
    const showFull = inspectionFullPayload.value || fullText.length <= MAX_INSPECTION_PREVIEW_CHARS;
    return {
      open: true as const,
      kind: "payload" as const,
      text: showFull ? fullText : `${fullText.slice(0, MAX_INSPECTION_PREVIEW_CHARS)}\n… (truncated)`,
      truncated: !showFull,
      totalChars: fullText.length,
    };
  });

  return (
    <details
      class="inspection"
      open={inspectionOpen}
      onToggle={(e: Event) => {
        const isOpen = (e.currentTarget as HTMLDetailsElement).open;
        if (inspectionOpen.value !== isOpen) {
          inspectionOpen.value = isOpen;
        }
        if (isOpen && !selectedRequestId.value) {
          selectedRequestId.value = requestId;
        }
      }}
    >
      <summary>Captured request detail</summary>
      <div class="tabs">
        {["Overview", "Headers", "Body", "Gateway trace"].map(tab => (
          <button
            type="button"
            aria-pressed={mapSignal(inspectionTab, current => ariaBool(current === tab))}
            onClick={() => {
              if (inspectionTab.value !== tab) {
                inspectionFullPayload.value = false;
                inspectionTab.value = tab;
              }
            }}
          >
            {tab}
          </button>
        ))}
      </div>
      {mapSignal(openBodyState, state => {
        if (!state.open) return null;
        if (state.kind === "error") return <p>{state.error}</p>;
        if (state.kind === "unavailable") return <p>Details unavailable</p>;
        return (
          <>
            <pre>{state.text}</pre>
            {state.truncated && (
              <button
                type="button"
                class="inspection-expand"
                onClick={() => {
                  inspectionFullPayload.value = true;
                }}
              >
                {`Show full payload (${Math.round(state.totalChars / 1024)} KB)`}
              </button>
            )}
          </>
        );
      })}
      {mapSignal(replayDisabled, disabled => (
        <button
          type="button"
          disabled={disabled}
          onClick={() => replaySelectedRequest(requestId)}
        >
          <Icon name="replay" /> Replay
        </button>
      ))}
      <p role="status">
        {mapSignal(visibleReplayResult, text => (requestId === selectedId.value ? text : ""))}
      </p>
    </details>
  );
}

function InspectorAsk({ r }: { r: Traffic }) {
  return (
    <>
      {mapSignal(askOpenSignal, open => (
        <section class={open ? "ask is-open" : "ask"} id="pearl-ask" aria-label="Investigation draft">
          <button
            type="button"
            class="ask-toggle"
            id="pearl-ask-toggle"
            aria-expanded={ariaBool(open)}
            aria-controls="pearl-ask-panel"
            onClick={() => {
              const next = !askOpenSignal.value;
              askOpenSignal.value = next;
              if (next && typeof requestAnimationFrame === "function" && typeof document !== "undefined") {
                requestAnimationFrame(() => {
                  document.getElementById("pearl-ask")?.scrollIntoView({ block: "nearest" });
                });
              }
            }}
          >
            <Icon name="terminal" />
            <span class="ask-title">Ask agent</span>
            <span class="ask-hint">Draft a read-only investigation</span>
            <Icon name="chevron" class="ask-chev" />
          </button>
          {open && (
            <div class="ask-panel" id="pearl-ask-panel">
              <div class="ask-panel-head">
                <span class="ask-panel-label">Investigation draft</span>
                {mapSignal(copyState, state => (
                  <button
                    type="button"
                    class={`copy-btn${state === "copied" ? " is-copied" : state === "fallback" ? " is-fallback" : ""}`}
                    id="pearl-copy-btn"
                    onClick={() => void handleCopyDraft(r)}
                  >
                    <Icon name="copy" class="copy-ico" />
                    <Icon name="check" class="check-ico" />
                    <span id="pearl-copy-label">
                      {state === "copied" ? "Copied" : state === "fallback" ? "Selected" : "Copy"}
                    </span>
                  </button>
                ))}
              </div>
              <p class="ask-draft" id="pearl-ask-draft">
                {buildInvestigationDraft(r)}
              </p>
              {mapSignal(copyState, state => (
                <div
                  class={`copy-status${state === "fallback" ? " is-error" : ""}`}
                  id="pearl-copy-status"
                  role="status"
                  aria-live="polite"
                >
                  {copyStatus}
                </div>
              ))}
            </div>
          )}
        </section>
      ))}
    </>
  );
}

function Inspector({ requestId }: { requestId: string }) {
  const showCapturedDetail = !isReferenceMode();
  const activeTraffic = derived<Traffic | undefined>(() => {
    const row = visibleRows.value.find(item => item.id === requestId);
    if (!row) return undefined;
    if (isReferenceMode()) return row;
    const d = detail.value;
    if (d.id !== requestId || !d.value) return row;
    const original = snapshot.value.requests.find(item => item.id === requestId);
    if (!original) return row;
    return getDetailedTraffic(original, d.value);
  });

  return (
    <main class="detail-pane" aria-labelledby="pearl-detail-title">
      {mapSignal(activeTraffic, r => (r ? <InspectorHead r={r} /> : null))}
      <div class="detail-body" id="pearl-detail-body">
        {mapSignal(activeTraffic, r => (r ? <InspectorOverview r={r} /> : null))}
        {showCapturedDetail && <CapturedDetail requestId={requestId} />}
        {mapSignal(activeTraffic, r => (r ? <InspectorAsk r={r} /> : null))}
      </div>
    </main>
  );
}

function TrafficRow({ row }: { row: ReadableSignal<Traffic> }) {
  const id = row.value.id;
  const isSelected = derived(() => selectedId.value === id);
  const iconName = derived(() => row.value.icon);

  return (
    <button
      type="button"
      class={mapSignal(isSelected, sel => `traffic-row${sel ? " is-selected" : ""}`)}
      role="option"
      data-id={id}
      aria-selected={mapSignal(isSelected, ariaBool)}
      tabIndex={mapSignal(isSelected, sel => (sel ? 0 : -1))}
      onClick={(e: MouseEvent) => {
        (e.currentTarget as HTMLElement | null)?.focus({ preventScroll: true });
        void selectRequest(id);
      }}
    >
      <span class="row-icon" aria-hidden="true">
        {mapSignal(iconName, name => <Icon name={name} />)}
      </span>
      <span class="row-copy">
        <span class="row-title">
          <span class="row-method">{mapSignal(row, r => r.method)}</span>
          {mapSignal(row, r => r.path)}
        </span>
        <span class="row-sub">
          {mapSignal(row, r => r.client)}
          <span class="row-sep">·</span>
          {mapSignal(row, r => sourceLabel(r))}
        </span>
      </span>
      <span class="row-result">
        <span class="row-latency">{mapSignal(row, r => seconds(r.totalMs))}</span>
        <span class={mapSignal(row, r => `row-state ${r.tone === "error" ? "is-error" : "is-ok"}`)}>
          <span class="state-dot" aria-hidden="true" />
          {mapSignal(row, r => r.verdict)}
          <span class="state-code">{mapSignal(row, r => r.finalCode || "—")}</span>
        </span>
      </span>
    </button>
  );
}

export function RequestsView() {
  const filterKeys: readonly FilterKey[] = ["all", "proxy", "gateway", "offload"];

  return (
    <>
      <Rail />
      <div class="app">
        <section class="traffic-pane" aria-label="Traffic requests pane">
          <nav class="source-nav" aria-label="Traffic source">
            {filterKeys.map(key => {
              const baseClass = key === "all" ? "all-btn" : key === "offload" ? "offload-btn" : "peer";
              return (
                <button
                  type="button"
                  data-filter={key}
                  class={mapSignal(activeFilter, f => `${baseClass}${key === f ? " is-active" : ""}`)}
                  aria-pressed={mapSignal(activeFilter, f => ariaBool(key === f))}
                  onClick={() => setFilter(key)}
                >
                  <Icon name={FILTER_META[key].icon} />
                  {key === "proxy" || key === "gateway" ? (
                    <span class="peer-top">
                      <span class="peer-name">{FILTER_META[key].label}</span>
                    </span>
                  ) : (
                    FILTER_META[key].label
                  )}
                  {key === "all" && <span class="nav-count">{mapSignal(rows, items => items.length)}</span>}
                </button>
              );
            })}
            <button
              type="button"
              class="search-trigger"
              aria-label="Search requests"
              title="Search requests"
              aria-expanded={mapSignal(searchOpenSignal, ariaBool)}
              aria-controls="pearl-search-input"
              onClick={openSearch}
            >
              <svg class="ico" viewBox="0 0 24 24" aria-hidden="true">
                <circle cx="11" cy="11" r="8" />
                <path d="m21 21-4.35-4.35" />
              </svg>
            </button>
          </nav>

          {mapSignal(searchOpenSignal, open =>
            open ? (
              <input
                id="pearl-search-input"
                class="search"
                type="search"
                aria-label="Search requests"
                placeholder="Search requests"
                value={searchQuery}
                onInput={(e: Event) => {
                  searchQuery.value = (e.target as HTMLInputElement).value;
                }}
              />
            ) : null,
          )}

          <div
            class="traffic-list"
            id="pearl-traffic-list"
            role="listbox"
            tabIndex={-1}
            aria-label={mapSignal(activeFilter, f => `${FILTER_META[f].label} requests`)}
            onKeyDown={(e: KeyboardEvent) => {
              handleListKeyDown(e);
            }}
          >
            {mapSignal(hasVisibleRows, hasRows =>
              hasRows ? (
                keyed(visibleRows, r => r.id, row => <TrafficRow row={row} />)
              ) : (
                <p class="empty">
                  {mapSignal(isConnectedOrReference, ready =>
                    ready ? "No matching requests" : "Offline · no captured requests",
                  )}
                </p>
              ),
            )}
          </div>

          <div class="list-foot">
            <span class="foot-hint">
              <span class="foot-arrow" aria-hidden="true">
                <Icon name="up" />
              </span>
              <span class="foot-arrow" aria-hidden="true">
                <Icon name="down" />
              </span>{" "}
              select
            </span>
            <span class="foot-origin" id="pearl-list-origin">
              {mapSignal(activeFilter, f => FILTER_META[f].origin)}
            </span>
          </div>
        </section>

        {mapSignal(selectedId, id =>
          id ? (
            <Inspector requestId={id} />
          ) : (
            <main class="detail-pane">
              <p class="empty">Select a request to inspect it.</p>
            </main>
          ),
        )}
      </div>
    </>
  );
}
