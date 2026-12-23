import { derived, mapSignal, signal } from "meowjsx/signal";
import { searchQuery, selectedRequestId, snapshot, theme, type View } from "../data";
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
import { Crab, Icon, SelectChevron, Sprite, ViewIcon } from "./workbench-icons";
import "../workbench.css";

export type FilterKey = "all" | "proxy" | "gateway" | "offload";

export interface HostChrome {
  desktop: boolean;
  hiddenMacTitlebar: boolean;
}

const FILTER_META: Record<FilterKey, { icon: string; label: string; origin: string }> = {
  all: { icon: "list", label: "All traffic", origin: "Proxy :23880 · Gateway :23881" },
  proxy: { icon: "route", label: "Proxy", origin: "Proxy :23880" },
  gateway: { icon: "server", label: "Gateway", origin: "Gateway :23881" },
  offload: { icon: "route", label: "Offload", origin: "Offload · :23880 → :23881" },
};

const NAV_VIEWS: readonly (readonly [View, string])[] = [
  ["requests", "Requests"],
  ["gateway", "Gateway"],
  ["offload", "Offload"],
  ["rules", "Rules"],
  ["daemon", "Daemon"],
  ["settings", "Settings"],
];

const ariaBool = (value: boolean): "true" | "false" => (value ? "true" : "false");

export function detectHostChrome(
  env: { mygo?: unknown; platform?: string; userAgent?: string } = typeof window !== "undefined"
    ? {
        mygo: window.mygo,
        platform: typeof navigator !== "undefined" ? navigator.platform : "",
        userAgent: typeof navigator !== "undefined" ? navigator.userAgent : "",
      }
    : {},
): HostChrome {
  const desktop = Boolean(env.mygo);
  const isMac = /mac/i.test(env.platform ?? "") || /macintosh|mac os x/i.test(env.userAgent ?? "");
  return { desktop, hiddenMacTitlebar: desktop && isMac };
}

export const activeFilter = signal<FilterKey>("all");
const face = signal("System");
const fonts = signal<string[]>([]);
export const recordingSignal = signal<RecordingState | undefined>(undefined);
export const referenceRecordingSignal = signal(true);
const recordingBusy = signal(false);
export const recordingErrorSignal = signal("");
const detail = signal<{ id: string; value?: RequestDetail; error?: string }>({ id: "" });
export const askOpenSignal = signal(false);
const copyState = signal<"idle" | "copied" | "fallback">("idle");
const copyStatus = signal("");
const inspectionTab = signal("Overview");
export const searchOpenSignal = signal(false);
export const navOpenSignal = signal(false);
const replayResult = signal("");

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

const rows = derived<Traffic[]>(() => {
  if (referenceMode.value) return referenceData.value ?? [];
  return snapshot.value.requests.map(r => trafficFromRequest(r));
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
  return rows.value.filter(r => matchesTrafficFilter(r, filter, query));
});

export const selectedRow = derived<Traffic | undefined>(
  () => visibleRows.value.find(r => r.id === selectedRequestId.value) ?? visibleRows.value[0],
);

const selectedId = derived(() => selectedRow.value?.id ?? "");

const effectiveRecording = derived<RecordingState | undefined>(() =>
  referenceMode.value
    ? { recording: referenceRecordingSignal.value, id: "reference" }
    : recordingSignal.value,
);

let detailRevision = 0;
let recordingRevision = 0;
let copyTimer: ReturnType<typeof setTimeout> | undefined;
let copyBusy = false;
let themeOverridden = false;

function resetCopy() {
  if (copyTimer !== undefined) {
    clearTimeout(copyTimer);
    copyTimer = undefined;
  }
  copyState.value = "idle";
  copyStatus.value = "";
}

export async function selectRequest(id: string) {
  const changed = detail.value.id !== id;
  selectedRequestId.value = id;
  if (changed) {
    resetCopy();
    replayResult.value = "";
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

selectedId.subscribe(id => {
  if (id && detail.value.id !== id) void selectRequest(id);
});

export function setFilter(next: FilterKey) {
  activeFilter.value = next;
  const shown = visibleRows.value;
  if (shown.length && !shown.some(r => r.id === selectedRequestId.value)) {
    void selectRequest(shown[0].id);
  }
}

export function openSearch() {
  navOpenSignal.value = false;
  searchOpenSignal.value = true;
  if (typeof requestAnimationFrame === "function" && typeof document !== "undefined") {
    requestAnimationFrame(() => {
      document.getElementById("pearl-search-input")?.focus();
    });
  }
}

export function toggleSearch() {
  if (searchOpenSignal.value) {
    navOpenSignal.value = false;
    searchOpenSignal.value = false;
    searchQuery.value = "";
  } else {
    openSearch();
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
    recordingSignal.value = current;
    recordingErrorSignal.value = "";
  } catch {
    if (rev !== recordingRevision || isReferenceMode()) return;
    recordingSignal.value = undefined;
    recordingErrorSignal.value = "Recording state unavailable";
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
  navOpenSignal.value = false;
  askOpenSignal.value = false;
  recordingSignal.value = undefined;
  referenceRecordingSignal.value = true;
  recordingBusy.value = false;
  recordingErrorSignal.value = "";
  detail.value = { id: "" };
  replayResult.value = "";
  referenceMode.value = false;
  referenceData.value = undefined;
  detailRevision = 0;
  recordingRevision = 0;
  resetCopy();
}

function applyTheme(value: "light" | "dark", manual: boolean) {
  if (manual) themeOverridden = true;
  theme.value = value;
  if (typeof document !== "undefined") {
    document.documentElement.style.colorScheme = value;
  }
}

if (typeof window !== "undefined" && typeof document !== "undefined") {
  if (typeof window.matchMedia === "function") {
    const colorSchemeQuery = window.matchMedia("(prefers-color-scheme: dark)");
    applyTheme(colorSchemeQuery.matches ? "dark" : "light", false);
    colorSchemeQuery.addEventListener?.("change", event => {
      if (!themeOverridden) {
        applyTheme(event.matches ? "dark" : "light", false);
      }
    });
  }
  if (document.fonts && typeof document.fonts.load === "function") {
    for (const name of ["Inter", "Geist"]) {
      void document.fonts
        .load(`500 13px ${name}`, "Gateway")
        .then(result => {
          if (result.length && !fonts.value.includes(name)) {
            fonts.value = [...fonts.value, name];
          }
        })
        .catch(() => {});
    }
  }
  document.addEventListener("pointerdown", event => {
    if (!navOpenSignal.value) return;
    const target = event.target as Element | null;
    if (!target || !target.closest(".brand-nav")) {
      navOpenSignal.value = false;
    }
  });
  document.addEventListener("keydown", event => {
    if (!document.getElementById("cb-pearl")) return;
    if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === "f") {
      event.preventDefault();
      openSearch();
      return;
    }
    if (event.key === "Escape" && searchOpenSignal.value && !navOpenSignal.value) {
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
  });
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

function handleNavMenuKeyDown(e: KeyboardEvent) {
  const menu = document.getElementById("workbench-nav-menu");
  const items = menu ? Array.from(menu.querySelectorAll<HTMLElement>("[role='menuitem']")) : [];
  if (e.key === "Escape") {
    e.preventDefault();
    navOpenSignal.value = false;
    document.querySelector<HTMLElement>(".brand-trigger")?.focus();
    return;
  }
  if (!items.length) return;
  const activeIndex = items.indexOf(document.activeElement as HTMLElement);
  if (e.key === "ArrowDown") {
    e.preventDefault();
    items[(activeIndex + 1 + items.length) % items.length].focus();
  } else if (e.key === "ArrowUp") {
    e.preventDefault();
    items[(activeIndex - 1 + items.length) % items.length].focus();
  } else if (e.key === "Home") {
    e.preventDefault();
    items[0].focus();
  } else if (e.key === "End") {
    e.preventDefault();
    items[items.length - 1].focus();
  }
}

function Header() {
  return (
    <header class="bar">
      <div class="brand brand-nav">
        <button
          type="button"
          class="brand-trigger"
          aria-haspopup="menu"
          aria-expanded={mapSignal(navOpenSignal, open => ariaBool(open))}
          aria-controls="workbench-nav-menu"
          aria-label="Crabbro navigation"
          title="Switch workbench view"
          onClick={() => {
            navOpenSignal.value = !navOpenSignal.value;
          }}
          onKeyDown={(e: KeyboardEvent) => {
            if (e.key === "Escape" && navOpenSignal.value) {
              e.preventDefault();
              navOpenSignal.value = false;
            } else if (e.key === "ArrowDown") {
              e.preventDefault();
              navOpenSignal.value = true;
              requestAnimationFrame(() => {
                document.querySelector<HTMLElement>("#workbench-nav-menu [role='menuitem']")?.focus();
              });
            }
          }}
        >
          <Crab />
          <span class="brand-name">Crabbro</span>
          <SelectChevron class="brand-chev" />
        </button>
        {mapSignal(navOpenSignal, open =>
          open ? (
            <div
              id="workbench-nav-menu"
              class="brand-menu"
              role="menu"
              aria-label="Workbench views"
              onKeyDown={(e: KeyboardEvent) => handleNavMenuKeyDown(e)}
            >
              {NAV_VIEWS.map(([id, label]) => (
                <a
                  href={`#${id}`}
                  role="menuitem"
                  aria-current={id === "requests" ? "page" : undefined}
                  class={id === "requests" ? "is-current" : ""}
                  onClick={() => {
                    navOpenSignal.value = false;
                  }}
                >
                  <ViewIcon view={id} />{label}
                </a>
              ))}
              <button
                type="button"
                role="menuitem"
                aria-expanded={mapSignal(searchOpenSignal, open => ariaBool(open))}
                aria-controls="pearl-search-input"
                onClick={() => toggleSearch()}
              >
                Search
              </button>
            </div>
          ) : null,
        )}
      </div>

      <div class="capture">
        <div class="capture-copy">
          {mapSignal(effectiveRecording, r => (
            <div class="capture-label" id="pearl-record-label">
              {r ? (r.recording ? "Recording" : "Paused") : "Recording unknown"}
            </div>
          ))}
        </div>
        {mapSignal(recordingBusy, isBusy =>
          mapSignal(effectiveRecording, r => (
            <button
              type="button"
              class="record-control"
              id="pearl-record-toggle"
              role="switch"
              aria-labelledby="pearl-record-label"
              aria-checked={ariaBool(Boolean(r?.recording))}
              disabled={isBusy || !r}
              onClick={() => void toggleRecording()}
            >
              <span class="switch-track" aria-hidden="true">
                <span class="switch-thumb" />
              </span>
            </button>
          )),
        )}
        {mapSignal(recordingErrorSignal, err =>
          err ? (
            <span class="capture-err" role="status" title={err} aria-label={err}>
              ⚠
            </span>
          ) : null,
        )}
      </div>

      <div class="test-type">
        <div class="typebox">
          {mapSignal(fonts, available => (
            <select
              id="cb-font"
              aria-label="Interface font"
              value={face}
              onChange={(e: Event) => {
                face.value = (e.target as HTMLSelectElement).value;
              }}
            >
              {["System", "Inter", "Geist"].map(f => (
                <option value={f} disabled={f !== "System" && !available.includes(f)} selected={face.value === f}>
                  {f}
                </option>
              ))}
            </select>
          ))}
          <SelectChevron />
        </div>
        <div class="modes" role="group" aria-label="Appearance">
          {mapSignal(theme, currentTheme => (
            <>
              <button
                type="button"
                data-mode="day"
                aria-label="Light"
                aria-pressed={ariaBool(currentTheme === "light")}
                title="Light"
                onClick={() => applyTheme("light", true)}
              >
                <svg class="ico" viewBox="0 0 24 24" aria-hidden="true">
                  <circle cx="12" cy="12" r="4" />
                  <path d="M12 2v2m0 16v2M2 12h2m16 0h2M5 5l1.5 1.5M17.5 17.5 19 19M5 19l1.5-1.5m11-11L19 5" />
                </svg>
              </button>
              <button
                type="button"
                data-mode="night"
                aria-label="Dark"
                aria-pressed={ariaBool(currentTheme === "dark")}
                title="Dark"
                onClick={() => applyTheme("dark", true)}
              >
                <svg class="ico" viewBox="0 0 24 24" aria-hidden="true">
                  <path d="M20.8 14A9 9 0 0 1 10 3.2a9 9 0 1 0 10.8 10.8Z" />
                </svg>
              </button>
            </>
          ))}
        </div>
      </div>
    </header>
  );
}

function parseClockMs(r: Traffic): number {
  if (r.timestamp !== undefined) return r.timestamp;
  const parts = r.time.split(":");
  if (parts.length !== 3) return Number.NaN;
  const [h, m, s] = parts.map(Number);
  if (![h, m, s].every(Number.isFinite)) return Number.NaN;
  return (h * 3600 + m * 60 + s) * 1000;
}

function Rail({ items, selected }: { items: Traffic[]; selected?: Traffic }) {
  const times = items.map(parseClockMs).filter(Number.isFinite);
  const end = times.length ? Math.ceil(Math.max(...times) / 30_000) * 30_000 : 0;
  const start = Math.min(end - 240_000, ...times);
  const span = Math.max(end - start, 1);
  const formatTick = (t: number) =>
    new Date(t).toLocaleTimeString("en-GB", {
      hour: "2-digit",
      minute: "2-digit",
      ...(end < 86_400_000 ? { timeZone: "UTC" } : {}),
    });

  return (
    <div class="ruler" aria-label="Request timeline">
      <div class="lane-names">
        <span>Selected</span>
        <span class="mono" id="cb-time">
          {selected?.time ?? "—"}
        </span>
        <span>Proxy</span>
        <small>:23880</small>
        <span>Gateway</span>
        <small>:23881</small>
      </div>
      <div class="scale">
        <div class="ticks">
          {[0.125, 0.375, 0.625, 0.875].map(ratio => (
            <span>{times.length ? formatTick(start + span * ratio) : "—"}</span>
          ))}
        </div>
        <div id="cb-events">
          {items
            .filter(r => Number.isFinite(parseClockMs(r)))
            .map(r => (
              <button
                type="button"
                class={r.tone === "error" ? "impulse error" : "impulse"}
                style={{ left: `${((parseClockMs(r) - start) / span) * 100}%` }}
                title={`${r.time} · ${r.client} · ${r.finalCode}`}
                aria-label={`${r.time} ${r.client} ${r.path}`}
                aria-pressed={ariaBool(r.id === selected?.id)}
                onClick={() => {
                  void selectRequest(r.id);
                  requestAnimationFrame(() => {
                    const row = document.querySelector<HTMLElement>(".traffic-row.is-selected");
                    row?.focus({ preventScroll: true });
                    row?.scrollIntoView({ block: "nearest" });
                  });
                }}
              >
                {r.proxy && <i />}
                {r.gateway && <i class="g" />}
              </button>
            ))}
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

function Inspector({ r }: { r: Traffic }) {
  const nodes = buildTimelineNodes(r);
  const attemptsLabel = `${r.hops.length} ${r.hops.length === 1 ? "attempt" : "attempts"}`;
  const waterfallAria = r.hops.length
    ? `${r.hops.map(h => `${h.name} ${h.code ?? ""} took ${duration(h.ms)}`).join(", then ")}. Total ${seconds(r.totalMs)}.`
    : `Total ${seconds(r.totalMs)}.`;
  const showCapturedDetail = !isReferenceMode();

  return (
    <main class="detail-pane" aria-labelledby="pearl-detail-title">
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

      <div class="detail-body" id="pearl-detail-body">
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

        {showCapturedDetail &&
          mapSignal(detail, d =>
            d.id === r.id ? (
              <details class="inspection">
                <summary>Captured request detail</summary>
                <div class="tabs">
                  {["Overview", "Headers", "Body", "Gateway trace"].map(tab => (
                    <button
                      type="button"
                      onClick={() => {
                        inspectionTab.value = tab;
                      }}
                    >
                      {tab}
                    </button>
                  ))}
                </div>
                {d.error ? (
                  <p>{d.error}</p>
                ) : d.value ? (
                  mapSignal(inspectionTab, tab => (
                    <pre>
                      {JSON.stringify(
                        tab === "Headers"
                          ? {
                              request: d.value?.request.requestHeaders,
                              response: d.value?.request.responseHeaders,
                              headers: d.value?.headers,
                            }
                          : tab === "Body"
                            ? { request: d.value?.body, response: d.value?.responseBody }
                            : tab === "Gateway trace"
                              ? d.value?.request.gateway
                              : d.value?.request,
                        null,
                        2,
                      ) ?? "Unavailable"}
                    </pre>
                  ))
                ) : (
                  <p>Details unavailable</p>
                )}
                {mapSignal(snapshot, s => (
                  <button
                    type="button"
                    disabled={!s.connected}
                    onClick={async () => {
                      try {
                        replayResult.value = JSON.stringify(await replayRequest(r.id), null, 2);
                      } catch {
                        replayResult.value = "Replay failed.";
                      }
                    }}
                  >
                    <Icon name="replay" /> Replay
                  </button>
                ))}
                <p role="status">{replayResult}</p>
              </details>
            ) : null,
          )}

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
      </div>
    </main>
  );
}

function Workbench() {
  const filterKeys: readonly FilterKey[] = ["all", "proxy", "gateway", "offload"];

  return (
    <>
      {mapSignal(visibleRows, shown =>
        mapSignal(selectedRow, r => <Rail items={shown} selected={r} />),
      )}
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
            {mapSignal(visibleRows, shown =>
              shown.length ? (
                shown.map(r => (
                  <button
                    type="button"
                    class={mapSignal(selectedId, id => `traffic-row${r.id === id ? " is-selected" : ""}`)}
                    role="option"
                    data-id={r.id}
                    aria-selected={mapSignal(selectedId, id => ariaBool(r.id === id))}
                    tabIndex={mapSignal(selectedId, id => (r.id === id ? 0 : -1))}
                    onClick={(e: MouseEvent) => {
                      (e.currentTarget as HTMLElement | null)?.focus({ preventScroll: true });
                      void selectRequest(r.id);
                    }}
                  >
                    <span class="row-icon" aria-hidden="true">
                      <Icon name={r.icon} />
                    </span>
                    <span class="row-copy">
                      <span class="row-title">
                        <span class="row-method">{r.method}</span>
                        {r.path}
                      </span>
                      <span class="row-sub">
                        {r.client}
                        <span class="row-sep">·</span>
                        {sourceLabel(r)}
                      </span>
                    </span>
                    <span class="row-result">
                      <span class="row-latency">{seconds(r.totalMs)}</span>
                      <span class={`row-state ${r.tone === "error" ? "is-error" : "is-ok"}`}>
                        <span class="state-dot" aria-hidden="true" />
                        {r.verdict}
                        <span class="state-code">{r.finalCode || "—"}</span>
                      </span>
                    </span>
                  </button>
                ))
              ) : (
                <p class="empty">
                  {mapSignal(snapshot, s =>
                    s.connected || isReferenceMode()
                      ? "No matching requests"
                      : "Offline · no captured requests",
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

        {mapSignal(selectedRow, r =>
          r ? (
            mapSignal(detail, d => {
              const original = isReferenceMode()
                ? undefined
                : snapshot.value.requests.find(item => item.id === r.id);
              const active =
                original && d.id === r.id && d.value ? trafficFromRequest(original, d.value) : r;
              return <Inspector r={active} />;
            })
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

export function RequestsView({ chrome = detectHostChrome() }: { chrome?: HostChrome } = {}) {
  return (
    <div
      id="cb-pearl"
      aria-label="Traffic inspector"
      data-host={chrome.desktop ? "desktop" : undefined}
      data-titlebar={chrome.hiddenMacTitlebar ? "hidden-macos" : undefined}
      data-recording={mapSignal(effectiveRecording, r => (r?.recording ? "on" : "off"))}
      data-appearance={mapSignal(theme, t => (t === "dark" ? "night" : "day"))}
      data-face={face}
    >
      <Sprite />
      <Header />
      <Workbench />
    </div>
  );
}
