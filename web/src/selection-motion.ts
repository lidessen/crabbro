export const SELECTION_MOTION_DURATION_MS = 190;
export const SELECTION_MOTION_EASING = "cubic-bezier(.2,.72,.22,1)";
const PENDING_EXPIRY_MS = 250;
const MOTION_ATTR = "data-selection-motion";
const PILL_ATTR = "data-selection-pill";
const STYLE_ATTR = "data-selection-motion-style";

export type SelectionGroupId =
  | "workspace-nav"
  | "gw-nav"
  | "gw-usage-windows"
  | "modes"
  | "ops-rules-filters"
  | "source-nav"
  | "inspection-tabs";

export interface SelectionGroupSpec {
  readonly id: SelectionGroupId;
  readonly containerSelector: string;
  readonly itemSelector: string;
  readonly selectedSelector: string;
  readonly fallbackBgVar: "--accent-soft" | "--highlight";
}

export const SELECTION_GROUPS: readonly SelectionGroupSpec[] = [
  {
    id: "workspace-nav",
    containerSelector: ".workspace-nav",
    itemSelector: "a[href]",
    selectedSelector: 'a[aria-current="page"]',
    fallbackBgVar: "--accent-soft",
  },
  {
    id: "gw-nav",
    containerSelector: ".gw-nav",
    itemSelector: "a.gw-tab",
    selectedSelector: 'a.gw-tab.is-active, a.gw-tab[aria-current="page"]',
    fallbackBgVar: "--accent-soft",
  },
  {
    id: "gw-usage-windows",
    containerSelector: ".gw-usage-windows",
    itemSelector: "button.gw-usage-window",
    selectedSelector: 'button.gw-usage-window.is-selected, button.gw-usage-window[aria-pressed="true"]',
    fallbackBgVar: "--accent-soft",
  },
  {
    id: "modes",
    containerSelector: ".modes",
    itemSelector: "button[data-mode]",
    selectedSelector: 'button[data-mode][aria-pressed="true"]',
    fallbackBgVar: "--highlight",
  },
  {
    id: "ops-rules-filters",
    containerSelector: ".ops-rules-filters",
    itemSelector: "button.ops-rules-filter",
    selectedSelector: 'button.ops-rules-filter[aria-pressed="true"]',
    fallbackBgVar: "--highlight",
  },
  {
    id: "source-nav",
    containerSelector: ".source-nav",
    itemSelector: "button[data-filter]",
    selectedSelector: 'button[data-filter].is-active, button[data-filter][aria-pressed="true"]',
    fallbackBgVar: "--accent-soft",
  },
  {
    id: "inspection-tabs",
    containerSelector: ".inspection .tabs",
    itemSelector: "button",
    selectedSelector: 'button[aria-pressed="true"]',
    fallbackBgVar: "--accent-soft",
  },
];

export interface MotionRect {
  readonly x: number;
  readonly y: number;
  readonly width: number;
  readonly height: number;
}

export interface RectLike {
  readonly left: number;
  readonly top: number;
  readonly width: number;
  readonly height: number;
}

export interface ContainerOffsets {
  readonly clientLeft?: number;
  readonly clientTop?: number;
  readonly scrollLeft?: number;
  readonly scrollTop?: number;
}

export function relativeRect(
  rect: RectLike,
  containerRect: RectLike,
  offsets: ContainerOffsets = {},
): MotionRect {
  return {
    x: rect.left - containerRect.left - (offsets.clientLeft || 0) + (offsets.scrollLeft || 0),
    y: rect.top - containerRect.top - (offsets.clientTop || 0) + (offsets.scrollTop || 0),
    width: rect.width,
    height: rect.height,
  };
}

export function isUsableRect(rect: MotionRect): boolean {
  return (
    Number.isFinite(rect.x) &&
    Number.isFinite(rect.y) &&
    Number.isFinite(rect.width) &&
    Number.isFinite(rect.height) &&
    rect.width > 0 &&
    rect.height > 0
  );
}

export function sameRect(a: MotionRect, b: MotionRect, epsilon = 0.5): boolean {
  return (
    Math.abs(a.x - b.x) <= epsilon &&
    Math.abs(a.y - b.y) <= epsilon &&
    Math.abs(a.width - b.width) <= epsilon &&
    Math.abs(a.height - b.height) <= epsilon
  );
}

export function sameRow(a: MotionRect, b: MotionRect): boolean {
  const aCenter = a.y + a.height / 2;
  const bCenter = b.y + b.height / 2;
  const tolerance = Math.max(4, Math.min(a.height, b.height) * 0.5);
  return Math.abs(aCenter - bCenter) <= tolerance;
}

export function isTransparentColor(color: string): boolean {
  const value = color.trim().toLowerCase();
  if (!value || value === "transparent") return true;
  if (value.startsWith("rgba(") && value.endsWith(")")) {
    const parts = value.slice(5, -1).split(",");
    if (parts.length === 4) {
      const alpha = Number.parseFloat(parts[3].trim());
      return Number.isFinite(alpha) && alpha === 0;
    }
  }
  const slashIndex = value.indexOf("/");
  if (slashIndex !== -1 && value.endsWith(")")) {
    const rawAlpha = value.slice(slashIndex + 1, -1).trim();
    const alpha = rawAlpha.endsWith("%")
      ? Number.parseFloat(rawAlpha.slice(0, -1))
      : Number.parseFloat(rawAlpha);
    return Number.isFinite(alpha) && alpha === 0;
  }
  return false;
}

export function getItemKey(item: Element, index: number): string {
  const filter = item.getAttribute("data-filter");
  if (filter) return `filter:${filter}`;
  const mode = item.getAttribute("data-mode");
  if (mode) return `mode:${mode}`;
  const href = item.getAttribute("href");
  if (href) return `href:${href}`;
  const text = item.textContent?.trim();
  if (text) return `text:${text}`;
  return `idx:${index}`;
}

function buildMotionStyles(): string {
  const containers = SELECTION_GROUPS.map(g => g.containerSelector).join(", ");
  const items = SELECTION_GROUPS.map(
    g => `#cb-pearl ${g.containerSelector}[${MOTION_ATTR}] > ${g.itemSelector}`,
  ).join(",\n");
  const selected = SELECTION_GROUPS.flatMap(g =>
    g.selectedSelector
      .split(",")
      .map(sel => `#cb-pearl ${g.containerSelector}[${MOTION_ATTR}="active"] > ${sel.trim()}`),
  ).join(",\n");

  return `#cb-pearl :is(${containers})[${MOTION_ATTR}] {
  position: relative;
  isolation: isolate;
}
${items} {
  position: relative;
  z-index: 1;
  transition-property: color !important;
}
${selected} {
  background-color: transparent !important;
  background-image: none !important;
  box-shadow: none !important;
}
#cb-pearl [${MOTION_ATTR}] > [${PILL_ATTR}] {
  position: absolute;
  top: 0;
  left: 0;
  z-index: 0;
  box-sizing: border-box;
  margin: 0;
  border: 0;
  padding: 0;
  pointer-events: none;
  box-shadow: none !important;
  transform-origin: 0 0;
  will-change: transform, width, height;
}`;
}

interface PendingTransition {
  readonly spec: SelectionGroupSpec;
  fromRect: MotionRect;
  fromKey: string;
  targetKey: string;
  timer: number | null;
}

interface ActiveTransition {
  readonly spec: SelectionGroupSpec;
  readonly container: HTMLElement;
  readonly targetItem: Element;
  readonly pill: HTMLElement;
  readonly animation: Animation;
}

export interface SelectionMotionOptions {
  root?: HTMLElement;
  win?: Window;
  doc?: Document;
}

function isDisabledItem(item: Element): boolean {
  if ("disabled" in item && Boolean((item as HTMLButtonElement).disabled)) return true;
  return item.hasAttribute("disabled") || item.getAttribute("aria-disabled") === "true";
}

function isElementLike(value: EventTarget | null): value is Element {
  return value !== null && typeof (value as Element).closest === "function";
}

function findDirectChild(container: Element, candidate: Element): boolean {
  return candidate.parentElement === container;
}

function getItemIndex(container: Element, spec: SelectionGroupSpec, target: Element): number {
  const items = container.querySelectorAll(spec.itemSelector);
  for (let i = 0; i < items.length; i++) {
    if (items[i] === target) return i;
  }
  return -1;
}

function findSelected(
  container: Element,
  spec: SelectionGroupSpec,
): { item: Element; key: string } | null {
  const items = container.querySelectorAll(spec.itemSelector);
  for (let i = 0; i < items.length; i++) {
    const item = items[i];
    if (findDirectChild(container, item) && item.matches(spec.selectedSelector)) {
      return { item, key: getItemKey(item, i) };
    }
  }
  return null;
}

function measureRelative(element: Element, container: HTMLElement): MotionRect {
  return relativeRect(element.getBoundingClientRect(), container.getBoundingClientRect(), {
    clientLeft: container.clientLeft,
    clientTop: container.clientTop,
    scrollLeft: container.scrollLeft,
    scrollTop: container.scrollTop,
  });
}

function settleContainer(
  container: HTMLElement,
  pill: HTMLElement | null,
  targetItem: Element | null,
  win: Window,
) {
  if (pill && pill.parentNode) {
    pill.parentNode.removeChild(pill);
  }
  if (!container.hasAttribute(MOTION_ATTR)) return;
  // Switch off background suppression while keeping background transitions disabled
  // for this style commit so the real selected background takes over without blinking.
  container.setAttribute(MOTION_ATTR, "settle");
  if (targetItem && targetItem.isConnected) {
    void win.getComputedStyle(targetItem).backgroundColor;
  }
  container.removeAttribute(MOTION_ATTR);
}

function applyPillGeometry(pill: HTMLElement, rect: MotionRect) {
  pill.style.width = `${rect.width}px`;
  pill.style.height = `${rect.height}px`;
  pill.style.transform = `translate3d(${rect.x}px, ${rect.y}px, 0)`;
}

export function installSelectionMotion(options: SelectionMotionOptions = {}): () => void {
  const win = options.win ?? (typeof window !== "undefined" ? window : undefined);
  const doc = options.doc ?? (typeof document !== "undefined" ? document : undefined);
  const root = options.root ?? doc?.querySelector<HTMLElement>("#app") ?? undefined;
  if (!win || !doc || !root) return () => {};

  const styleEl = doc.createElement("style");
  styleEl.setAttribute(STYLE_ATTR, "");
  styleEl.textContent = buildMotionStyles();
  const styleHost = doc.head ?? doc.documentElement;
  styleHost?.appendChild(styleEl);

  const reducedMotionQuery =
    typeof win.matchMedia === "function"
      ? win.matchMedia("(prefers-reduced-motion: reduce)")
      : null;
  const prefersReducedMotion = () => Boolean(reducedMotionQuery?.matches);

  const pending = new Map<SelectionGroupId, PendingTransition>();
  const active = new Map<SelectionGroupId, ActiveTransition>();
  let scheduledFrame: number | null = null;
  let disposed = false;

  const clearPendingEntry = (groupId: SelectionGroupId) => {
    const entry = pending.get(groupId);
    if (!entry) return;
    if (entry.timer !== null) {
      win.clearTimeout(entry.timer);
      entry.timer = null;
    }
    pending.delete(groupId);
  };

  const cancelActiveEntry = (groupId: SelectionGroupId) => {
    const entry = active.get(groupId);
    if (!entry) return;
    active.delete(groupId);
    try {
      entry.animation.onfinish = null;
      entry.animation.oncancel = null;
      entry.animation.cancel();
    } catch {
      // Animation may already be finished or detached.
    }
    settleContainer(entry.container, entry.pill, entry.targetItem, win);
  };

  const cancelAll = () => {
    if (scheduledFrame !== null) {
      win.cancelAnimationFrame(scheduledFrame);
      scheduledFrame = null;
    }
    for (const id of [...pending.keys()]) clearPendingEntry(id);
    for (const id of [...active.keys()]) cancelActiveEntry(id);
  };

  const pruneDisconnected = () => {
    for (const [id, entry] of [...active.entries()]) {
      if (!entry.container.isConnected) cancelActiveEntry(id);
    }
  };

  const matchTarget = (
    rawTarget: EventTarget | null,
  ): { spec: SelectionGroupSpec; container: HTMLElement; item: Element } | null => {
    if (!isElementLike(rawTarget)) return null;
    for (const spec of SELECTION_GROUPS) {
      const item = rawTarget.closest(spec.itemSelector);
      if (!item) continue;
      const container = item.closest<HTMLElement>(spec.containerSelector);
      if (!container || !root.contains(container) || !findDirectChild(container, item)) continue;
      return { spec, container, item };
    }
    return null;
  };

  const startSlide = (
    spec: SelectionGroupSpec,
    container: HTMLElement,
    targetItem: Element,
    fromRect: MotionRect,
    toRect: MotionRect,
  ) => {
    if (prefersReducedMotion()) {
      cancelActiveEntry(spec.id);
      return;
    }
    if (!isUsableRect(fromRect) || !isUsableRect(toRect)) {
      cancelActiveEntry(spec.id);
      return;
    }
    if (sameRect(fromRect, toRect) || !sameRow(fromRect, toRect)) {
      cancelActiveEntry(spec.id);
      return;
    }

    // Read settled target visuals with background transitions paused, before hiding it.
    const previousAttr = container.getAttribute(MOTION_ATTR);
    container.setAttribute(MOTION_ATTR, "settle");
    const targetStyle = win.getComputedStyle(targetItem);
    const rawBg = targetStyle.backgroundColor;
    const backgroundColor = isTransparentColor(rawBg) ? `var(${spec.fallbackBgVar})` : rawBg;
    const borderRadius = targetStyle.borderRadius || "6px";
    if (previousAttr === null) {
      container.removeAttribute(MOTION_ATTR);
    } else {
      container.setAttribute(MOTION_ATTR, previousAttr);
    }

    const pill = doc.createElement("span");
    pill.setAttribute(PILL_ATTR, "");
    pill.setAttribute("aria-hidden", "true");
    pill.style.backgroundColor = backgroundColor;
    pill.style.borderRadius = borderRadius;
    pill.style.boxShadow = "none";
    applyPillGeometry(pill, toRect);

    if (typeof pill.animate !== "function") {
      cancelActiveEntry(spec.id);
      return;
    }

    // Cancel any previous animation only right before replacing it so there is no snap gap.
    cancelActiveEntry(spec.id);

    container.setAttribute(MOTION_ATTR, "active");
    container.appendChild(pill);

    const keyframes: Keyframe[] = [
      {
        transform: `translate3d(${fromRect.x}px, ${fromRect.y}px, 0)`,
        width: `${fromRect.width}px`,
        height: `${fromRect.height}px`,
      },
      {
        transform: `translate3d(${toRect.x}px, ${toRect.y}px, 0)`,
        width: `${toRect.width}px`,
        height: `${toRect.height}px`,
      },
    ];

    const animation = pill.animate(keyframes, {
      duration: SELECTION_MOTION_DURATION_MS,
      easing: SELECTION_MOTION_EASING,
      fill: "none",
    });

    const entry: ActiveTransition = { spec, container, targetItem, pill, animation };
    active.set(spec.id, entry);

    const finish = () => {
      if (active.get(spec.id) !== entry) return;
      active.delete(spec.id);
      settleContainer(container, pill, targetItem, win);
    };

    animation.onfinish = finish;
    animation.oncancel = finish;
  };

  const resolvePending = () => {
    scheduledFrame = null;
    if (disposed) return;
    if (prefersReducedMotion()) {
      cancelAll();
      return;
    }
    pruneDisconnected();

    for (const [groupId, entry] of [...pending.entries()]) {
      const container = root.querySelector<HTMLElement>(entry.spec.containerSelector);
      if (!container) {
        clearPendingEntry(groupId);
        cancelActiveEntry(groupId);
        continue;
      }
      const next = findSelected(container, entry.spec);
      if (!next) {
        clearPendingEntry(groupId);
        cancelActiveEntry(groupId);
        continue;
      }
      if (next.key === entry.fromKey) {
        continue;
      }

      const liveActive = active.get(groupId);
      const fromRect =
        liveActive && liveActive.container.isConnected && liveActive.pill.isConnected
          ? measureRelative(liveActive.pill, liveActive.container)
          : entry.fromRect;
      const toRect = measureRelative(next.item, container);

      startSlide(entry.spec, container, next.item, fromRect, toRect);

      if (next.key === entry.targetKey) {
        clearPendingEntry(groupId);
      } else {
        entry.fromKey = next.key;
        entry.fromRect = toRect;
      }
    }
  };

  const scheduleResolve = () => {
    if (disposed || pending.size === 0 || scheduledFrame !== null) return;
    scheduledFrame = win.requestAnimationFrame(resolvePending);
  };

  const armPending = (spec: SelectionGroupSpec, container: HTMLElement, targetItem: Element) => {
    if (disposed || prefersReducedMotion() || isDisabledItem(targetItem)) return;
    const current = findSelected(container, spec);
    if (!current) return;

    const targetIndex = getItemIndex(container, spec, targetItem);
    const targetKey = getItemKey(targetItem, targetIndex);
    const liveActive = active.get(spec.id);
    const existing = pending.get(spec.id);

    if (existing) {
      // Keep the pre-rerender visual snapshot (e.g. keydown followed by synthesized click,
      // or rapid click before hashchange) and update only the latest destination key.
      existing.targetKey = targetKey;
      if (existing.timer !== null) win.clearTimeout(existing.timer);
      existing.timer = win.setTimeout(() => clearPendingEntry(spec.id), PENDING_EXPIRY_MS);
      scheduleResolve();
      return;
    }

    if (targetKey === current.key && !liveActive) return;

    const fromRect =
      liveActive && liveActive.container.isConnected && liveActive.pill.isConnected
        ? measureRelative(liveActive.pill, liveActive.container)
        : measureRelative(current.item, container);
    if (!isUsableRect(fromRect)) return;

    const entry: PendingTransition = {
      spec,
      fromRect,
      fromKey: current.key,
      targetKey,
      timer: win.setTimeout(() => clearPendingEntry(spec.id), PENDING_EXPIRY_MS),
    };
    pending.set(spec.id, entry);
    scheduleResolve();
  };

  const onClick = (event: MouseEvent) => {
    if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) {
      return;
    }
    const match = matchTarget(event.target);
    if (!match) return;
    armPending(match.spec, match.container, match.item);
  };

  const onKeyDown = (event: KeyboardEvent) => {
    if (event.repeat || event.isComposing || event.metaKey || event.ctrlKey || event.altKey) {
      return;
    }
    const match = matchTarget(event.target);
    if (!match) return;
    const tag = match.item.tagName.toLowerCase();
    const isEnter = event.key === "Enter" && (tag === "a" || tag === "button");
    const isSpace = (event.key === " " || event.key === "Spacebar") && tag === "button";
    if (!isEnter && !isSpace) return;
    armPending(match.spec, match.container, match.item);
  };

  const onHashChange = () => {
    if (disposed) return;
    pruneDisconnected();
    scheduleResolve();
  };

  const onResize = () => {
    if (disposed) return;
    cancelAll();
  };

  const onReducedMotionChange = (event: MediaQueryListEvent) => {
    if (event.matches) cancelAll();
  };

  root.addEventListener("click", onClick, true);
  root.addEventListener("keydown", onKeyDown, true);
  win.addEventListener("hashchange", onHashChange);
  win.addEventListener("resize", onResize, { passive: true });
  reducedMotionQuery?.addEventListener?.("change", onReducedMotionChange);

  return () => {
    if (disposed) return;
    disposed = true;
    cancelAll();
    root.removeEventListener("click", onClick, true);
    root.removeEventListener("keydown", onKeyDown, true);
    win.removeEventListener("hashchange", onHashChange);
    win.removeEventListener("resize", onResize);
    reducedMotionQuery?.removeEventListener?.("change", onReducedMotionChange);
    styleEl.parentNode?.removeChild(styleEl);
  };
}
