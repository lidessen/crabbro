import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import {
  SELECTION_GROUPS,
  SELECTION_MOTION_DURATION_MS,
  SELECTION_MOTION_EASING,
  getItemKey,
  installSelectionMotion,
  isTransparentColor,
  isUsableRect,
  relativeRect,
  sameRect,
  sameRow,
  type RectLike,
} from "../src/selection-motion";

interface FakeAnimation {
  keyframes: Keyframe[];
  options: KeyframeAnimationOptions;
  cancelled: boolean;
  finished: boolean;
  onfinish: ((ev: AnimationPlaybackEvent) => void) | null;
  oncancel: ((ev: AnimationPlaybackEvent) => void) | null;
  cancel: () => void;
  finish: () => void;
}

type Listener = (event: unknown) => void;

function matchesSimple(el: FakeElement, rawSelector: string): boolean {
  const selector = rawSelector.trim();
  if (!selector) return false;
  const tagMatch = selector.match(/^[a-z]+/i);
  if (tagMatch && el.tagName.toLowerCase() !== tagMatch[0].toLowerCase()) return false;

  const classRegex = /\.([a-zA-Z0-9_-]+)/g;
  for (let m = classRegex.exec(selector); m; m = classRegex.exec(selector)) {
    const classes = (el.getAttribute("class") ?? "").split(/\s+/).filter(Boolean);
    if (!classes.includes(m[1])) return false;
  }

  const attrRegex = /\[([^=\]]+)(?:="([^"]*)")?\]/g;
  for (let m = attrRegex.exec(selector); m; m = attrRegex.exec(selector)) {
    const [, name, expected] = m;
    if (!el.hasAttribute(name)) return false;
    if (expected !== undefined && el.getAttribute(name) !== expected) return false;
  }
  return true;
}

function matchesSelector(el: FakeElement, selectorList: string): boolean {
  return selectorList.split(",").some(raw => {
    const parts = raw.trim().split(/\s+/);
    if (!matchesSimple(el, parts[parts.length - 1])) return false;
    let cursor = el.parentElement;
    for (let i = parts.length - 2; i >= 0; i--) {
      let found = false;
      while (cursor) {
        if (matchesSimple(cursor, parts[i])) {
          cursor = cursor.parentElement;
          found = true;
          break;
        }
        cursor = cursor.parentElement;
      }
      if (!found) return false;
    }
    return true;
  });
}

class FakeElement {
  readonly tagName: string;
  readonly attrs = new Map<string, string>();
  readonly style: Record<string, string> = {};
  readonly children: FakeElement[] = [];
  readonly animations: FakeAnimation[] = [];
  parentElement: FakeElement | null = null;
  textContent = "";
  disabled = false;
  clientLeft = 0;
  clientTop = 0;
  scrollLeft = 0;
  scrollTop = 0;
  computedBg = "rgb(200, 220, 230)";
  computedRadius = "6px";
  rect: RectLike = { left: 0, top: 0, width: 0, height: 0 };
  mutations: string[] = [];
  trackMutations = false;
  connected = true;
  private listeners = new Map<string, { fn: Listener; capture: boolean }[]>();

  constructor(tagName: string, attrs: Record<string, string> = {}, text = "") {
    this.tagName = tagName.toUpperCase();
    for (const [k, v] of Object.entries(attrs)) this.attrs.set(k, v);
    this.textContent = text;
    if ("disabled" in attrs) this.disabled = true;
  }

  get parentNode(): FakeElement | null {
    return this.parentElement;
  }

  get isConnected(): boolean {
    let cur: FakeElement | null = this;
    while (cur) {
      if (!cur.connected) return false;
      if (cur.tagName === "DOCUMENT") return true;
      cur = cur.parentElement;
    }
    return false;
  }

  getAttribute(name: string): string | null {
    return this.attrs.get(name) ?? null;
  }

  setAttribute(name: string, value: string): void {
    if (this.trackMutations) this.mutations.push(`setAttribute:${name}=${value}`);
    this.attrs.set(name, value);
    if (name === "disabled") this.disabled = true;
  }

  removeAttribute(name: string): void {
    if (this.trackMutations) this.mutations.push(`removeAttribute:${name}`);
    this.attrs.delete(name);
    if (name === "disabled") this.disabled = false;
  }

  hasAttribute(name: string): boolean {
    return this.attrs.has(name);
  }

  appendChild(child: FakeElement): FakeElement {
    if (this.trackMutations) this.mutations.push(`appendChild:${child.tagName}`);
    if (child.parentElement) child.parentElement.removeChild(child);
    child.parentElement = this;
    this.children.push(child);
    return child;
  }

  removeChild(child: FakeElement): FakeElement {
    if (this.trackMutations) this.mutations.push(`removeChild:${child.tagName}`);
    const idx = this.children.indexOf(child);
    if (idx !== -1) this.children.splice(idx, 1);
    child.parentElement = null;
    return child;
  }

  contains(other: FakeElement | null): boolean {
    let cur = other;
    while (cur) {
      if (cur === this) return true;
      cur = cur.parentElement;
    }
    return false;
  }

  matches(selector: string): boolean {
    return matchesSelector(this, selector);
  }

  closest(selector: string): FakeElement | null {
    let cur: FakeElement | null = this;
    while (cur) {
      if (cur.matches(selector)) return cur;
      cur = cur.parentElement;
    }
    return null;
  }

  querySelector(selector: string): FakeElement | null {
    return this.querySelectorAll(selector)[0] ?? null;
  }

  querySelectorAll(selector: string): FakeElement[] {
    const out: FakeElement[] = [];
    const walk = (node: FakeElement) => {
      for (const child of node.children) {
        if (child.matches(selector)) out.push(child);
        walk(child);
      }
    };
    walk(this);
    return out;
  }

  getBoundingClientRect(): RectLike {
    return this.rect;
  }

  animate(keyframes: Keyframe[], options: KeyframeAnimationOptions): FakeAnimation {
    const anim: FakeAnimation = {
      keyframes,
      options,
      cancelled: false,
      finished: false,
      onfinish: null,
      oncancel: null,
      cancel() {
        if (anim.cancelled || anim.finished) return;
        anim.cancelled = true;
        anim.oncancel?.({} as AnimationPlaybackEvent);
      },
      finish() {
        if (anim.cancelled || anim.finished) return;
        anim.finished = true;
        anim.onfinish?.({} as AnimationPlaybackEvent);
      },
    };
    this.animations.push(anim);
    return anim;
  }

  addEventListener(type: string, fn: Listener, options?: boolean | AddEventListenerOptions): void {
    const capture = typeof options === "boolean" ? options : Boolean(options?.capture);
    const list = this.listeners.get(type) ?? [];
    list.push({ fn, capture });
    this.listeners.set(type, list);
  }

  removeEventListener(type: string, fn: Listener, options?: boolean | AddEventListenerOptions): void {
    const capture = typeof options === "boolean" ? options : Boolean(options?.capture);
    const list = this.listeners.get(type);
    if (!list) return;
    this.listeners.set(
      type,
      list.filter(entry => !(entry.fn === fn && entry.capture === capture)),
    );
  }

  listenerCount(type: string): number {
    return this.listeners.get(type)?.length ?? 0;
  }

  dispatch(type: string, event: Record<string, unknown> = {}): void {
    const target = (event.target as FakeElement | undefined) ?? this;
    const payload = { target, ...event };
    const chain: FakeElement[] = [];
    let cur: FakeElement | null = target;
    while (cur) {
      chain.unshift(cur);
      cur = cur.parentElement;
    }
    for (const node of chain) {
      for (const entry of [...(node.listeners.get(type) ?? [])]) {
        if (entry.capture) entry.fn(payload);
      }
    }
    for (const node of [...chain].reverse()) {
      for (const entry of [...(node.listeners.get(type) ?? [])]) {
        if (!entry.capture) entry.fn(payload);
      }
    }
  }
}

function createHarness(options: { reducedMotion?: boolean } = {}) {
  const docEl = new FakeElement("DOCUMENT");
  const head = new FakeElement("HEAD");
  const root = new FakeElement("DIV", { id: "app" });
  const shell = new FakeElement("DIV", { id: "cb-pearl", "data-appearance": "day" });
  docEl.appendChild(head);
  docEl.appendChild(root);
  root.appendChild(shell);

  let nextRafId = 1;
  const rafQueue = new Map<number, FrameRequestCallback>();
  let nextTimerId = 1;
  const timers = new Map<number, () => void>();
  const styleReads: { el: FakeElement; motionAttr: string | null }[] = [];

  let reducedMatches = Boolean(options.reducedMotion);
  const mqlListeners: Listener[] = [];
  const winListeners = new Map<string, Listener[]>();
  const createdPills: FakeElement[] = [];

  const doc = {
    head,
    documentElement: docEl,
    createElement(tag: string) {
      const el = new FakeElement(tag);
      if (tag === "span") createdPills.push(el);
      return el;
    },
    querySelector: (sel: string) => docEl.querySelector(sel),
  };

  const win = {
    matchMedia() {
      return {
        get matches() {
          return reducedMatches;
        },
        addEventListener(_type: string, fn: Listener) {
          mqlListeners.push(fn);
        },
        removeEventListener(_type: string, fn: Listener) {
          const idx = mqlListeners.indexOf(fn);
          if (idx !== -1) mqlListeners.splice(idx, 1);
        },
      };
    },
    getComputedStyle(el: FakeElement) {
      const container = el.parentElement;
      styleReads.push({ el, motionAttr: container?.getAttribute("data-selection-motion") ?? null });
      return {
        backgroundColor: el.computedBg,
        borderRadius: el.computedRadius,
      };
    },
    requestAnimationFrame(cb: FrameRequestCallback) {
      const id = nextRafId++;
      rafQueue.set(id, cb);
      return id;
    },
    cancelAnimationFrame(id: number) {
      rafQueue.delete(id);
    },
    setTimeout(cb: () => void) {
      const id = nextTimerId++;
      timers.set(id, cb);
      return id;
    },
    clearTimeout(id: number) {
      timers.delete(id);
    },
    addEventListener(type: string, fn: Listener) {
      const list = winListeners.get(type) ?? [];
      list.push(fn);
      winListeners.set(type, list);
    },
    removeEventListener(type: string, fn: Listener) {
      const list = winListeners.get(type);
      if (!list) return;
      winListeners.set(
        type,
        list.filter(entry => entry !== fn),
      );
    },
    dispatch(type: string) {
      for (const fn of [...(winListeners.get(type) ?? [])]) fn({});
    },
    setReducedMotion(next: boolean) {
      reducedMatches = next;
      for (const fn of [...mqlListeners]) fn({ matches: next });
    },
    flushRaf() {
      const pending = [...rafQueue.values()];
      rafQueue.clear();
      for (const cb of pending) cb(0);
    },
    flushTimers() {
      const pending = [...timers.values()];
      timers.clear();
      for (const cb of pending) cb();
    },
    timerCount: () => timers.size,
    rafCount: () => rafQueue.size,
    listenerCount: (type: string) => winListeners.get(type)?.length ?? 0,
    mqlListenerCount: () => mqlListeners.length,
  };

  const stop = installSelectionMotion({
    root: root as unknown as HTMLElement,
    win: win as unknown as Window,
    doc: doc as unknown as Document,
  });

  return { head, root, shell, win, doc, createdPills, styleReads, stop };
}

function makeButton(
  attrs: Record<string, string>,
  text: string,
  rect: RectLike,
  bg = "rgba(49, 102, 117, 0.14)",
) {
  const el = new FakeElement("BUTTON", attrs, text);
  el.rect = rect;
  el.computedBg = bg;
  el.trackMutations = true;
  return el;
}

function makeLink(
  attrs: Record<string, string>,
  text: string,
  rect: RectLike,
  bg = "rgba(49, 102, 117, 0.14)",
) {
  const el = new FakeElement("A", attrs, text);
  el.rect = rect;
  el.computedBg = bg;
  el.trackMutations = true;
  return el;
}

describe("selection-motion geometry & helpers", () => {
  test("computes container-relative rects including border and scroll offsets", () => {
    expect(
      relativeRect(
        { left: 120, top: 44, width: 64, height: 28 },
        { left: 100, top: 40, width: 300, height: 36 },
        { clientLeft: 2, clientTop: 2, scrollLeft: 10, scrollTop: 1 },
      ),
    ).toEqual({ x: 28, y: 3, width: 64, height: 28 });
    expect(isUsableRect({ x: 0, y: 0, width: 40, height: 24 })).toBe(true);
    expect(isUsableRect({ x: 0, y: 0, width: 0, height: 24 })).toBe(false);
    expect(sameRect({ x: 1, y: 2, width: 30, height: 24 }, { x: 1.4, y: 2, width: 30, height: 24 })).toBe(true);
    expect(sameRect({ x: 1, y: 2, width: 30, height: 24 }, { x: 4, y: 2, width: 30, height: 24 })).toBe(false);
  });

  test("distinguishes same-row and wrapped cross-row transitions", () => {
    expect(sameRow({ x: 0, y: 0, width: 60, height: 28 }, { x: 70, y: 1, width: 50, height: 28 })).toBe(true);
    expect(sameRow({ x: 0, y: 0, width: 60, height: 28 }, { x: 0, y: 32, width: 60, height: 28 })).toBe(false);
    expect(sameRow({ x: 0, y: 0, width: 60, height: 24 }, { x: 0, y: 26, width: 60, height: 24 })).toBe(false);
  });

  test("detects transparent colors and generates stable item keys", () => {
    expect(isTransparentColor("")).toBe(true);
    expect(isTransparentColor("transparent")).toBe(true);
    expect(isTransparentColor("rgba(0, 0, 0, 0)")).toBe(true);
    expect(isTransparentColor("rgb(49 102 117 / 0)")).toBe(true);
    expect(isTransparentColor("rgb(49 102 117 / 0%)")).toBe(true);
    expect(isTransparentColor("rgba(49, 102, 117, 0.14)")).toBe(false);
    expect(isTransparentColor("rgb(49 102 117 / 12%)")).toBe(false);

    expect(getItemKey(new FakeElement("BUTTON", { "data-filter": "proxy" }, "Proxy") as unknown as Element, 0)).toBe("filter:proxy");
    expect(getItemKey(new FakeElement("BUTTON", { "data-mode": "night" }) as unknown as Element, 1)).toBe("mode:night");
    expect(getItemKey(new FakeElement("A", { href: "#gateway" }, "Gateway") as unknown as Element, 2)).toBe("href:#gateway");
    expect(getItemKey(new FakeElement("BUTTON", {}, "Overview") as unknown as Element, 3)).toBe("text:Overview");
    expect(getItemKey(new FakeElement("BUTTON", {}, "") as unknown as Element, 4)).toBe("idx:4");
  });

  test("registers all seven target groups with exact timing constants", () => {
    expect(SELECTION_MOTION_DURATION_MS).toBe(190);
    expect(SELECTION_MOTION_EASING).toBe("cubic-bezier(.2,.72,.22,1)");
    expect(SELECTION_GROUPS.map(g => g.id)).toEqual([
      "workspace-nav",
      "gw-nav",
      "gw-usage-windows",
      "modes",
      "ops-rules-filters",
      "source-nav",
      "inspection-tabs",
    ]);
    const byId = new Map(SELECTION_GROUPS.map(g => [g.id, g]));
    expect(byId.get("modes")?.fallbackBgVar).toBe("--highlight");
    expect(byId.get("ops-rules-filters")?.fallbackBgVar).toBe("--highlight");
    expect(byId.get("source-nav")?.itemSelector).toBe("button[data-filter]");
    expect(byId.get("inspection-tabs")?.containerSelector).toBe(".inspection .tabs");
  });
});

describe("selection-motion lifecycle", () => {
  test("suppresses movement on first load and passive remounts", () => {
    const h = createHarness();
    const nav = new FakeElement("DIV", { class: "ops-rules-filters" });
    nav.rect = { left: 0, top: 0, width: 200, height: 28 };
    const all = makeButton({ class: "ops-rules-filter", "aria-pressed": "true" }, "All", { left: 2, top: 2, width: 40, height: 24 });
    const enabled = makeButton({ class: "ops-rules-filter", "aria-pressed": "false" }, "Enabled", { left: 44, top: 2, width: 64, height: 24 });
    nav.appendChild(all);
    nav.appendChild(enabled);
    h.shell.appendChild(nav);

    h.win.flushRaf();
    expect(h.createdPills).toHaveLength(0);

    // Passive remount switches selection without user activation.
    h.shell.removeChild(nav);
    const nav2 = new FakeElement("DIV", { class: "ops-rules-filters" });
    nav2.rect = { left: 0, top: 0, width: 200, height: 28 };
    nav2.appendChild(makeButton({ class: "ops-rules-filter", "aria-pressed": "false" }, "All", { left: 2, top: 2, width: 40, height: 24 }));
    nav2.appendChild(makeButton({ class: "ops-rules-filter", "aria-pressed": "true" }, "Enabled", { left: 44, top: 2, width: 64, height: 24 }));
    h.shell.appendChild(nav2);
    h.win.flushRaf();
    expect(h.createdPills).toHaveLength(0);
    h.stop();
  });

  test("animates in-place .source-nav filters without mutating items, ignores .search-trigger, and hands off cleanly", () => {
    const h = createHarness();
    const nav = new FakeElement("NAV", { class: "source-nav" });
    nav.rect = { left: 10, top: 10, width: 320, height: 36 };
    const all = makeButton({ "data-filter": "all", class: "all-btn is-active", "aria-pressed": "true" }, "All traffic", { left: 10, top: 10, width: 80, height: 28 });
    const proxy = makeButton({ "data-filter": "proxy", class: "peer", "aria-pressed": "false" }, "Proxy", { left: 94, top: 10, width: 60, height: 28 }, "rgba(49, 102, 117, 0.16)");
    const search = makeButton({ class: "search-trigger", "aria-expanded": "false" }, "", { left: 290, top: 10, width: 28, height: 28 });
    nav.appendChild(all);
    nav.appendChild(proxy);
    nav.appendChild(search);
    h.shell.appendChild(nav);

    // Search trigger is not managed.
    search.dispatch("click", { button: 0 });
    h.win.flushRaf();
    expect(h.createdPills).toHaveLength(0);

    // Click Proxy filter button.
    proxy.dispatch("click", { button: 0 });
    all.setAttribute("class", "all-btn");
    all.setAttribute("aria-pressed", "false");
    proxy.setAttribute("class", "peer is-active");
    proxy.setAttribute("aria-pressed", "true");
    all.mutations = [];
    proxy.mutations = [];

    h.win.flushRaf();
    expect(h.createdPills).toHaveLength(1);
    const pill = h.createdPills[0];
    expect(pill.style.boxShadow).toBe("none");
    expect(pill.style.backgroundColor).toBe("rgba(49, 102, 117, 0.16)");
    expect(pill.animations).toHaveLength(1);
    expect(pill.animations[0].options).toEqual({
      duration: 190,
      easing: "cubic-bezier(.2,.72,.22,1)",
      fill: "none",
    });
    expect(pill.animations[0].keyframes).toEqual([
      { transform: "translate3d(0px, 0px, 0)", width: "80px", height: "28px" },
      { transform: "translate3d(84px, 0px, 0)", width: "60px", height: "28px" },
    ]);
    expect(nav.getAttribute("data-selection-motion")).toBe("active");
    expect(all.mutations).toHaveLength(0);
    expect(proxy.mutations).toHaveLength(0);
    expect(h.styleReads[0]?.motionAttr).toBe("settle");

    // Settle handoff removes pill, commits real bg with transitions paused, then drops attribute.
    h.styleReads.length = 0;
    pill.animations[0].finish();
    expect(pill.parentElement).toBeNull();
    expect(nav.hasAttribute("data-selection-motion")).toBe(false);
    expect(h.styleReads[0]?.el).toBe(proxy);
    expect(h.styleReads[0]?.motionAttr).toBe("settle");
    h.stop();
  });

  test("preserves continuity across remounts (gw-nav via hashchange and modes day->night)", () => {
    const h = createHarness();
    const mountGwNav = (active: string) => {
      const existing = h.shell.querySelector(".gw-nav");
      if (existing) h.shell.removeChild(existing);
      const nav = new FakeElement("NAV", { class: "gw-nav" });
      nav.rect = { left: 20, top: 60, width: 400, height: 28 };
      const overview = makeLink(
        { href: "#gateway/overview", class: `gw-tab${active === "overview" ? " is-active" : ""}`, ...(active === "overview" ? { "aria-current": "page" } : {}) },
        "Overview",
        { left: 20, top: 60, width: 84, height: 28 },
      );
      const plans = makeLink(
        { href: "#gateway/plans", class: `gw-tab${active === "plans" ? " is-active" : ""}`, ...(active === "plans" ? { "aria-current": "page" } : {}) },
        "Plans",
        { left: 108, top: 60, width: 64, height: 28 },
      );
      nav.appendChild(overview);
      nav.appendChild(plans);
      h.shell.appendChild(nav);
      return { nav, overview, plans };
    };

    const first = mountGwNav("overview");
    first.plans.dispatch("click", { button: 0 });
    // Before hashchange, first rAF sees no change yet and keeps pending alive.
    h.win.flushRaf();
    expect(h.createdPills).toHaveLength(0);

    // hashchange arrives and remounts .gw-nav with Plans selected.
    const second = mountGwNav("plans");
    h.win.dispatch("hashchange");
    h.win.flushRaf();
    expect(h.createdPills).toHaveLength(1);
    expect(h.createdPills[0].parentElement).toBe(second.nav);
    expect(h.createdPills[0].animations[0].keyframes).toEqual([
      { transform: "translate3d(0px, 0px, 0)", width: "84px", height: "28px" },
      { transform: "translate3d(88px, 0px, 0)", width: "64px", height: "28px" },
    ]);
    h.createdPills[0].animations[0].finish();

    // .modes day -> night remounts buttons and switches theme; pill reads NEW night color.
    const modes = new FakeElement("DIV", { class: "modes" });
    modes.rect = { left: 300, top: 10, width: 57, height: 28 };
    const day = makeButton({ "data-mode": "day", "aria-pressed": "true" }, "", { left: 302, top: 12, width: 26, height: 24 }, "rgba(246, 247, 246, 0.66)");
    const night = makeButton({ "data-mode": "night", "aria-pressed": "false" }, "", { left: 329, top: 12, width: 26, height: 24 }, "rgba(214, 226, 236, 0.135)");
    modes.appendChild(day);
    modes.appendChild(night);
    h.shell.appendChild(modes);

    night.dispatch("click", { button: 0 });
    h.shell.setAttribute("data-appearance", "night");
    modes.removeChild(day);
    modes.removeChild(night);
    const day2 = makeButton({ "data-mode": "day", "aria-pressed": "false" }, "", { left: 302, top: 12, width: 26, height: 24 }, "transparent");
    const night2 = makeButton({ "data-mode": "night", "aria-pressed": "true" }, "", { left: 329, top: 12, width: 26, height: 24 }, "rgba(214, 226, 236, 0.135)");
    modes.appendChild(day2);
    modes.appendChild(night2);

    h.win.flushRaf();
    expect(h.createdPills).toHaveLength(2);
    expect(h.createdPills[1].style.backgroundColor).toBe("rgba(214, 226, 236, 0.135)");
    h.stop();
  });

  test("interrupts rapid reselection from the live mid-flight pill rect and ignores stale finish", () => {
    const h = createHarness();
    const tabs = new FakeElement("DIV", { class: "tabs" });
    const inspection = new FakeElement("DETAILS", { class: "inspection" });
    inspection.appendChild(tabs);
    h.shell.appendChild(inspection);
    tabs.rect = { left: 0, top: 0, width: 320, height: 28 };

    const overview = makeButton({ "aria-pressed": "true" }, "Overview", { left: 0, top: 0, width: 70, height: 28 });
    const headers = makeButton({ "aria-pressed": "false" }, "Headers", { left: 74, top: 0, width: 66, height: 28 });
    const body = makeButton({ "aria-pressed": "false" }, "Body", { left: 144, top: 0, width: 52, height: 28 });
    tabs.appendChild(overview);
    tabs.appendChild(headers);
    tabs.appendChild(body);

    // First switch: Overview -> Headers.
    headers.dispatch("click", { button: 0 });
    overview.setAttribute("aria-pressed", "false");
    headers.setAttribute("aria-pressed", "true");
    h.win.flushRaf();
    expect(h.createdPills).toHaveLength(1);
    const pill1 = h.createdPills[0];
    const anim1 = pill1.animations[0];

    // Simulate mid-flight position before clicking Body.
    pill1.rect = { left: 40, top: 0, width: 68, height: 28 };
    body.dispatch("click", { button: 0 });
    headers.setAttribute("aria-pressed", "false");
    body.setAttribute("aria-pressed", "true");
    h.win.flushRaf();

    expect(anim1.cancelled).toBe(true);
    expect(h.createdPills).toHaveLength(2);
    const pill2 = h.createdPills[1];
    expect(pill2.animations[0].keyframes).toEqual([
      { transform: "translate3d(40px, 0px, 0)", width: "68px", height: "28px" },
      { transform: "translate3d(144px, 0px, 0)", width: "52px", height: "28px" },
    ]);

    // A stale onfinish callback from anim1 must not clear pill2.
    anim1.onfinish?.({} as AnimationPlaybackEvent);
    expect(pill2.parentElement).toBe(tabs);
    expect(tabs.getAttribute("data-selection-motion")).toBe("active");

    pill2.animations[0].finish();
    expect(pill2.parentElement).toBeNull();
    expect(tabs.hasAttribute("data-selection-motion")).toBe(false);
    h.stop();
  });

  test("skips cross-row transitions and supports keyboard activation", () => {
    const h = createHarness();
    const nav = new FakeElement("NAV", { class: "workspace-nav" });
    nav.rect = { left: 0, top: 0, width: 180, height: 60 };
    const req = makeLink({ href: "#requests", "aria-current": "page" }, "Requests", { left: 0, top: 0, width: 80, height: 28 });
    const gw = makeLink({ href: "#gateway" }, "Gateway", { left: 84, top: 0, width: 80, height: 28 });
    const rules = makeLink({ href: "#rules" }, "Rules", { left: 0, top: 32, width: 70, height: 28 });
    nav.appendChild(req);
    nav.appendChild(gw);
    nav.appendChild(rules);
    h.shell.appendChild(nav);

    // Keyboard Enter on same-row link animates; synthesized click preserves original capture.
    gw.dispatch("keydown", { key: "Enter" });
    gw.dispatch("click", { button: 0 });
    req.removeAttribute("aria-current");
    gw.setAttribute("aria-current", "page");
    h.win.dispatch("hashchange");
    h.win.flushRaf();
    expect(h.createdPills).toHaveLength(1);
    h.createdPills[0].animations[0].finish();

    // Cross-row move to Rules skips sliding.
    rules.dispatch("click", { button: 0 });
    gw.removeAttribute("aria-current");
    rules.setAttribute("aria-current", "page");
    h.win.dispatch("hashchange");
    h.win.flushRaf();
    expect(h.createdPills).toHaveLength(1);
    h.stop();
  });

  test("respects reduced motion, resize cancellation, missing targets, and idempotent teardown", () => {
    // Reduced motion suppresses initially.
    const reduced = createHarness({ reducedMotion: true });
    const winNav = new FakeElement("DIV", { class: "gw-usage-windows" });
    winNav.rect = { left: 0, top: 0, width: 140, height: 28 };
    const w1 = makeButton({ class: "gw-usage-window is-selected", "aria-pressed": "true" }, "1h", { left: 0, top: 0, width: 40, height: 28 });
    const w2 = makeButton({ class: "gw-usage-window", "aria-pressed": "false" }, "24h", { left: 42, top: 0, width: 44, height: 28 });
    winNav.appendChild(w1);
    winNav.appendChild(w2);
    reduced.shell.appendChild(winNav);
    w2.dispatch("click", { button: 0 });
    w1.setAttribute("aria-pressed", "false");
    w2.setAttribute("aria-pressed", "true");
    reduced.win.flushRaf();
    expect(reduced.createdPills).toHaveLength(0);
    reduced.stop();

    // Resize and reduced-motion change cancel active animations cleanly.
    const h = createHarness();
    const g = new FakeElement("DIV", { class: "gw-usage-windows" });
    g.rect = { left: 0, top: 0, width: 140, height: 28 };
    const a = makeButton({ class: "gw-usage-window is-selected", "aria-pressed": "true" }, "1h", { left: 0, top: 0, width: 40, height: 28 });
    const b = makeButton({ class: "gw-usage-window", "aria-pressed": "false" }, "24h", { left: 42, top: 0, width: 44, height: 28 });
    const c = makeButton({ class: "gw-usage-window", "aria-pressed": "false" }, "7d", { left: 88, top: 0, width: 40, height: 28 });
    g.appendChild(a);
    g.appendChild(b);
    g.appendChild(c);
    h.shell.appendChild(g);

    b.dispatch("click", { button: 0 });
    a.setAttribute("class", "gw-usage-window");
    a.setAttribute("aria-pressed", "false");
    b.setAttribute("class", "gw-usage-window is-selected");
    b.setAttribute("aria-pressed", "true");
    h.win.flushRaf();
    expect(h.createdPills).toHaveLength(1);
    h.win.dispatch("resize");
    expect(h.createdPills[0].animations[0].cancelled).toBe(true);
    expect(g.hasAttribute("data-selection-motion")).toBe(false);

    // Toggling reduced motion mid-flight cancels cleanly.
    c.dispatch("keydown", { key: " " });
    b.setAttribute("class", "gw-usage-window");
    b.setAttribute("aria-pressed", "false");
    c.setAttribute("class", "gw-usage-window is-selected");
    c.setAttribute("aria-pressed", "true");
    h.win.flushRaf();
    expect(h.createdPills).toHaveLength(2);
    h.win.setReducedMotion(true);
    expect(h.createdPills[1].animations[0].cancelled).toBe(true);
    expect(g.hasAttribute("data-selection-motion")).toBe(false);

    // Missing target cleans up without throwing.
    h.win.setReducedMotion(false);
    a.dispatch("click", { button: 0 });
    h.shell.removeChild(g);
    h.win.dispatch("hashchange");
    h.win.flushRaf();
    expect(h.win.timerCount()).toBe(0);

    // Expired unused pending capture does not trigger on a later passive remount.
    const g2 = new FakeElement("DIV", { class: "ops-rules-filters" });
    g2.rect = { left: 0, top: 0, width: 200, height: 28 };
    const rAll = makeButton({ class: "ops-rules-filter", "aria-pressed": "true" }, "All", { left: 2, top: 2, width: 40, height: 24 }, "transparent");
    const rOn = makeButton({ class: "ops-rules-filter", "aria-pressed": "false" }, "Enabled", { left: 44, top: 2, width: 64, height: 24 }, "transparent");
    g2.appendChild(rAll);
    g2.appendChild(rOn);
    h.shell.appendChild(g2);
    rOn.dispatch("click", { button: 0 });
    h.win.flushTimers();
    rAll.setAttribute("aria-pressed", "false");
    rOn.setAttribute("aria-pressed", "true");
    h.win.flushRaf();
    expect(h.createdPills).toHaveLength(2);

    // Transparent computed background falls back to group token (--highlight for secondary).
    rAll.dispatch("click", { button: 0 });
    rOn.setAttribute("aria-pressed", "false");
    rAll.setAttribute("aria-pressed", "true");
    h.win.flushRaf();
    expect(h.createdPills).toHaveLength(3);
    expect(h.createdPills[2].style.backgroundColor).toBe("var(--highlight)");
    h.createdPills[2].animations[0].finish();

    // Idempotent teardown removes style and all listeners.
    expect(h.head.querySelectorAll("style")).toHaveLength(1);
    h.stop();
    h.stop();
    expect(h.head.querySelectorAll("style")).toHaveLength(0);
    expect(h.root.listenerCount("click")).toBe(0);
    expect(h.root.listenerCount("keydown")).toBe(0);
    expect(h.win.listenerCount("hashchange")).toBe(0);
    expect(h.win.listenerCount("resize")).toBe(0);
    expect(h.win.mqlListenerCount()).toBe(0);
  });

  test("ignores disabled, modified, repeat, and composing activations", () => {
    const h = createHarness();
    const g = new FakeElement("DIV", { class: "gw-usage-windows" });
    g.rect = { left: 0, top: 0, width: 140, height: 28 };
    const a = makeButton({ class: "gw-usage-window is-selected", "aria-pressed": "true" }, "1h", { left: 0, top: 0, width: 40, height: 28 });
    const b = makeButton({ class: "gw-usage-window", "aria-pressed": "false", disabled: "" }, "24h", { left: 42, top: 0, width: 44, height: 28 });
    const c = makeButton({ class: "gw-usage-window", "aria-pressed": "false" }, "7d", { left: 88, top: 0, width: 40, height: 28 });
    g.appendChild(a);
    g.appendChild(b);
    g.appendChild(c);
    h.shell.appendChild(g);

    b.dispatch("click", { button: 0 });
    c.dispatch("click", { button: 0, metaKey: true });
    c.dispatch("click", { button: 1 });
    c.dispatch("keydown", { key: "Enter", repeat: true });
    c.dispatch("keydown", { key: " ", isComposing: true });
    expect(h.win.timerCount()).toBe(0);
    h.win.flushRaf();
    expect(h.createdPills).toHaveLength(0);
    h.stop();
  });

  test("handles rapid A -> B -> C before B hashchange settles", () => {
    const h = createHarness();
    const nav = new FakeElement("NAV", { class: "workspace-nav" });
    nav.rect = { left: 0, top: 0, width: 300, height: 28 };
    const a = makeLink({ href: "#requests", "aria-current": "page" }, "Requests", { left: 0, top: 0, width: 80, height: 28 });
    const b = makeLink({ href: "#gateway" }, "Gateway", { left: 84, top: 0, width: 80, height: 28 });
    const c = makeLink({ href: "#offload" }, "Offload", { left: 168, top: 0, width: 70, height: 28 });
    nav.appendChild(a);
    nav.appendChild(b);
    nav.appendChild(c);
    h.shell.appendChild(nav);

    // Click B, then C before B's hashchange arrives.
    b.dispatch("click", { button: 0 });
    c.dispatch("click", { button: 0 });

    // B's hashchange lands first -> animates A -> B and keeps pending for C.
    a.removeAttribute("aria-current");
    b.setAttribute("aria-current", "page");
    h.win.dispatch("hashchange");
    h.win.flushRaf();
    expect(h.createdPills).toHaveLength(1);
    h.createdPills[0].rect = { left: 48, top: 0, width: 80, height: 28 };

    // C's hashchange lands next -> redirects smoothly from live pill rect to C.
    b.removeAttribute("aria-current");
    c.setAttribute("aria-current", "page");
    h.win.dispatch("hashchange");
    h.win.flushRaf();
    expect(h.createdPills).toHaveLength(2);
    expect(h.createdPills[1].animations[0].keyframes).toEqual([
      { transform: "translate3d(48px, 0px, 0)", width: "80px", height: "28px" },
      { transform: "translate3d(168px, 0px, 0)", width: "70px", height: "28px" },
    ]);
    expect(h.win.timerCount()).toBe(0);
    h.stop();
  });

  test("main.tsx installs selection motion and disposes on HMR", () => {
    const main = readFileSync(new URL("../src/main.tsx", import.meta.url), "utf8");
    expect(main).toContain('import { installSelectionMotion } from "./selection-motion";');
    expect(main).toContain("const stopSelectionMotion = installSelectionMotion({ root });");
    expect(main).toContain("import.meta.hot.dispose(stopSelectionMotion);");
  });
});
