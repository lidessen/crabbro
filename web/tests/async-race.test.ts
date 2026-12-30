import { unwrap } from "meowjsx/signal";
import { Table, type TableProps } from "meowtail/components";
import { componentContent, snapshotVNode } from "./component-content";
import { afterEach, describe, expect, test } from "bun:test";
import { createRuntime, type VNode } from "meowjsx";
import { createWebRenderer } from "meowjsx/web";
import { DaemonView, resetDaemonViewState } from "../src/blocks/daemon-view";
import { OffloadView, resetOffloadViewState } from "../src/blocks/offload-view";
import {
  RequestsView,
  resetWorkbenchState,
  selectRequest,
} from "../src/blocks/requests-view";
import { RulesView, resetRulesViewState } from "../src/blocks/rules-view";
import {
  emptySnapshot,
  snapshot,
  type OffloadRule,
  type Request,
  type Rule,
  type Snapshot,
} from "../src/data";
import { refreshSnapshot, resetSnapshotStoreState } from "../src/snapshot-store";

interface Deferred<T> {
  promise: Promise<T>;
  resolve: (value: T | PromiseLike<T>) => void;
  reject: (reason?: unknown) => void;
}

function createDeferred<T>(): Deferred<T> {
  let resolve!: (value: T | PromiseLike<T>) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

const renderer = createWebRenderer(createRuntime());
const originalWindow = (globalThis as { window?: unknown }).window;

function mockBridge(call: (method: string, ...args: unknown[]) => Promise<unknown>) {
  (globalThis as { window?: unknown }).window = { mygo: { call } };
}

function visitNodes(node: unknown, visit: (vnode: VNode) => void) {
  if (!node || typeof node !== "object") return;
  if (Array.isArray(node)) {
    node.forEach(child => visitNodes(child, visit));
    return;
  }
  if ("value" in node) {
    visitNodes((node as { value: unknown }).value, visit);
    return;
  }
  const vnode = node as VNode & { type?: unknown; props?: Record<string, unknown> };
  if (typeof vnode.type === "function") {
    visit(vnode);
    visitNodes(componentContent(vnode), visit);
    return;
  }
  if (typeof vnode.type === "string") {
    visit(vnode);
    visitNodes(vnode.props?.children, visit);
  }
}

function collectText(node: unknown): string {
  if (typeof node === "string" || typeof node === "number") return String(node);
  if (!node || typeof node !== "object") return "";
  if (Array.isArray(node)) return node.map(collectText).join("");
  if ("value" in node) return collectText((node as { value: unknown }).value);
  const vnode = node as VNode & { type?: unknown; props?: Record<string, unknown> };
  if (typeof vnode.type === "function") {
    return collectText(componentContent(vnode));
  }
  return collectText(vnode.props?.children);
}

function findNodes(node: unknown, match: (vnode: VNode) => boolean): VNode[] {
  const results: VNode[] = [];
  visitNodes(node, vnode => {
    const snap = typeof vnode.type === "string" ? snapshotVNode(vnode) : vnode;
    if (match(snap)) results.push(snap);
  });
  return results;
}

function findButtonByText(node: unknown, label: string): VNode | undefined {
  return findNodes(node, n => n.type === "button" && collectText(n).trim() === label)[0];
}

function findRuleActionButton(node: unknown, ruleId: string): VNode | undefined {
  const table = findNodes(node, n => n.type === Table)[0];
  const row = table && unwrap((table.props as TableProps).rows).find(row => row.id === ruleId);
  return row && findNodes(row.cells, n => n.type === "button")[0];
}

function findOffloadActionButton(node: unknown, ruleName: string): VNode | undefined {
  const article = findNodes(node, n => n.type === "article" && n.props?.["aria-label"] === ruleName)[0];
  if (!article) return undefined;
  return findNodes(article, n => n.type === "button")[0];
}

function readInspectionStatusText(): string {
  const tree = RequestsView();
  const details = findNodes(tree, n => n.type === "details" && n.props?.class === "inspection")[0];
  if (!details) return "";
  const status = findNodes(details, n => n.type === "p" && n.props?.role === "status")[0];
  return status ? collectText(status) : "";
}

const ruleA: Rule & { source?: string } = {
  id: "rule-alpha",
  name: "Alpha offload",
  enabled: true,
  priority: 10,
  source: "file",
};
const ruleB: Rule & { source?: string } = {
  id: "rule-beta",
  name: "Beta offload",
  enabled: true,
  priority: 20,
  source: "file",
};
const offloadA: OffloadRule = {
  id: "rule-alpha",
  name: "Alpha offload",
  match: "POST example.test/alpha",
  targets: ["primary"],
  source: "file",
  enabled: true,
};
const offloadB: OffloadRule = {
  id: "rule-beta",
  name: "Beta offload",
  match: "POST example.test/beta",
  targets: ["secondary"],
  source: "file",
  enabled: true,
};

function makeSnapshot(overrides: Partial<Snapshot> = {}): Snapshot {
  return {
    ...emptySnapshot,
    connected: true,
    rulesAvailable: true,
    status: { version: "1.0.0", proxyAddr: "127.0.0.1:23880" },
    rules: [ruleA, ruleB],
    offloads: [offloadA, offloadB],
    ...overrides,
  };
}

function makeRequest(id: string, path: string): Request {
  return {
    id,
    method: "POST",
    url: `https://api.example.test${path}`,
    status: 200,
    startedAt: "2026-12-23T12:00:00Z",
    durationMs: 120,
    kind: "proxy",
    sourceId: "cli",
  };
}

afterEach(() => {
  resetSnapshotStoreState();
  resetRulesViewState();
  resetOffloadViewState();
  resetDaemonViewState();
  resetWorkbenchState();
  snapshot.value = emptySnapshot;
  if (originalWindow === undefined) {
    delete (globalThis as { window?: unknown }).window;
  } else {
    (globalThis as { window?: unknown }).window = originalWindow;
  }
});

describe("shared refreshSnapshot monotonic versioning", () => {
  test("out-of-order resolution across main/store and DaemonView never overwrites newer snapshot", async () => {
    const first = createDeferred<Snapshot>();
    const second = createDeferred<Snapshot>();
    let callIndex = 0;

    mockBridge(method => {
      if (method !== "Bridge.Snapshot") throw new Error(`unexpected ${method}`);
      callIndex += 1;
      return callIndex === 1 ? first.promise : second.promise;
    });

    const olderRefresh = refreshSnapshot();
    const daemonClick = findButtonByText(DaemonView(), "Refresh")!.props.onClick as () => Promise<void>;
    const newerDaemonRefresh = daemonClick();

    const newerData = makeSnapshot({ status: { version: "2.0.0", proxyAddr: "127.0.0.1:23880" } });
    second.resolve(newerData);
    await newerDaemonRefresh;

    expect(snapshot.value.status.version).toBe("2.0.0");
    expect(renderer.renderToHtml(DaemonView())).toContain("2.0.0");

    first.resolve(makeSnapshot({ status: { version: "1.0.0", proxyAddr: "127.0.0.1:23880" } }));
    const olderResult = await olderRefresh;

    expect(olderResult.status).toBe("stale");
    expect(snapshot.value.status.version).toBe("2.0.0");
    expect(renderer.renderToHtml(DaemonView())).toContain("2.0.0");
  });

  test("stale rejection never overwrites newer snapshot while latest rejection preserves state and reports error", async () => {
    const staleLoader = createDeferred<Snapshot>();
    const freshLoader = createDeferred<Snapshot>();

    const staleCall = refreshSnapshot(() => staleLoader.promise);
    const freshCall = refreshSnapshot(() => freshLoader.promise);

    const freshSnap = makeSnapshot({ status: { version: "3.1.0" } });
    freshLoader.resolve(freshSnap);
    const freshResult = await freshCall;

    expect(freshResult.status).toBe("applied");
    expect(snapshot.value.status.version).toBe("3.1.0");

    staleLoader.reject(new Error("stale transport failure"));
    const staleResult = await staleCall;

    expect(staleResult.status).toBe("stale");
    expect(snapshot.value.status.version).toBe("3.1.0");

    const latestFail = createDeferred<Snapshot>();
    const latestCall = refreshSnapshot(() => latestFail.promise);
    latestFail.reject(new Error("latest transport failure"));
    const latestResult = await latestCall;

    expect(latestResult.status).toBe("error");
    expect(snapshot.value.status.version).toBe("3.1.0");
  });

  test("stale DaemonView bridge rejection cannot overwrite a newer connected snapshot", async () => {
    const daemonSnap = createDeferred<Snapshot>();
    const newerSnap = createDeferred<Snapshot>();
    let snapCall = 0;

    mockBridge(method => {
      if (method !== "Bridge.Snapshot") throw new Error(`unexpected ${method}`);
      snapCall += 1;
      return snapCall === 1 ? daemonSnap.promise : newerSnap.promise;
    });

    const daemonClick = findButtonByText(DaemonView(), "Refresh")!.props.onClick as () => Promise<void>;
    const daemonRefresh = daemonClick();
    const mainRefresh = refreshSnapshot();

    newerSnap.resolve(makeSnapshot({ status: { version: "4.0.0", proxyAddr: "127.0.0.1:23880" } }));
    await mainRefresh;
    expect(snapshot.value.connected).toBe(true);
    expect(snapshot.value.status.version).toBe("4.0.0");

    daemonSnap.reject(new Error("socket reset"));
    await daemonRefresh;

    const daemonHtml = renderer.renderToHtml(DaemonView());
    expect(snapshot.value.connected).toBe(true);
    expect(snapshot.value.status.version).toBe("4.0.0");
    expect(daemonHtml).toContain("Connected");
    expect(daemonHtml).not.toContain("Could not refresh daemon status.");
    expect(findButtonByText(DaemonView(), "Refresh")!.props.disabled).toBe(false);
  });

  test("stale pre-mutation refresh cannot overwrite post-mutation RulesView or OffloadView results", async () => {
    snapshot.value = makeSnapshot();

    const preMutationSnap = createDeferred<Snapshot>();
    const postRulesMutationSnap = createDeferred<Snapshot>();
    const postOffloadMutationSnap = createDeferred<Snapshot>();
    let snapCalls = 0;

    mockBridge(async (method, ...args) => {
      if (method === "Bridge.SetRuleEnabled") {
        return { id: args[0], enabled: args[1], priority: 10 };
      }
      if (method === "Bridge.Snapshot") {
        snapCalls += 1;
        if (snapCalls === 1) return preMutationSnap.promise;
        if (snapCalls === 2) return postRulesMutationSnap.promise;
        return postOffloadMutationSnap.promise;
      }
      throw new Error(`unexpected ${method}`);
    });

    // 1. Background / page-switch refresh starts before any mutation
    const backgroundRefresh = refreshSnapshot();

    // 2. User disables rule-alpha in RulesView
    const rulesToggle = findRuleActionButton(RulesView(), ruleA.id)!.props.onClick as () => Promise<void>;
    const rulesPending = rulesToggle();

    // Wait for SetRuleEnabled to finish and trigger post-mutation refreshSnapshot
    await Promise.resolve();
    const afterAlphaDisabled = makeSnapshot({
      rules: [{ ...ruleA, enabled: false }, ruleB],
      offloads: [{ ...offloadA, enabled: false }, offloadB],
    });
    postRulesMutationSnap.resolve(afterAlphaDisabled);
    await rulesPending;

    expect(snapshot.value.rules.find(r => r.id === ruleA.id)?.enabled).toBe(false);

    // 3. Stale pre-mutation snapshot resolves late with enabled: true
    preMutationSnap.resolve(makeSnapshot());
    expect((await backgroundRefresh).status).toBe("stale");

    expect(snapshot.value.rules.find(r => r.id === ruleA.id)?.enabled).toBe(false);
    expect(renderer.renderToHtml(RulesView())).toContain(">Enable</button>");

    // 4. Rapid switch to OffloadView + toggle rule-beta racing with another stale refresh
    const staleNavSnap = createDeferred<Snapshot>();
    let navCallDone = false;
    const navRefresh = refreshSnapshot(() => {
      navCallDone = true;
      return staleNavSnap.promise;
    });
    expect(navCallDone).toBe(true);

    const offloadToggle = findOffloadActionButton(OffloadView(), offloadB.name)!.props.onClick as () => Promise<void>;
    const offloadPending = offloadToggle();
    await Promise.resolve();

    const afterBetaDisabled = makeSnapshot({
      rules: [{ ...ruleA, enabled: false }, { ...ruleB, enabled: false }],
      offloads: [{ ...offloadA, enabled: false }, { ...offloadB, enabled: false }],
    });
    postOffloadMutationSnap.resolve(afterBetaDisabled);
    await offloadPending;

    staleNavSnap.resolve(afterAlphaDisabled);
    expect((await navRefresh).status).toBe("stale");

    expect(snapshot.value.offloads.find(r => r.id === ruleB.id)?.enabled).toBe(false);
    expect(renderer.renderToHtml(OffloadView())).toContain("Enable rule");
  });
});

describe("same-rule duplicate submission prevention in Rules and Offload views", () => {
  test("blocks duplicate writes for the same rule within RulesView and across RulesView -> OffloadView while allowing other rules", async () => {
    snapshot.value = makeSnapshot();

    const alphaMutation = createDeferred<Rule>();
    const betaMutation = createDeferred<Rule>();
    const alphaPostSnap = createDeferred<Snapshot>();
    const betaPostSnap = createDeferred<Snapshot>();
    const mutationCalls: unknown[][] = [];
    let snapCount = 0;

    mockBridge((method, ...args) => {
      if (method === "Bridge.SetRuleEnabled") {
        mutationCalls.push([method, ...args]);
        return args[0] === ruleA.id ? alphaMutation.promise : betaMutation.promise;
      }
      if (method === "Bridge.Snapshot") {
        snapCount += 1;
        return snapCount === 1 ? alphaPostSnap.promise : betaPostSnap.promise;
      }
      return Promise.reject(new Error(`unexpected ${method}`));
    });

    // Start toggling rule-alpha from RulesView
    const rulesAlphaClick = findRuleActionButton(RulesView(), ruleA.id)!.props.onClick as () => Promise<void>;
    const alphaPending = rulesAlphaClick();

    // Duplicate click on rule-alpha in RulesView is blocked
    expect(findRuleActionButton(RulesView(), ruleA.id)!.props.disabled).toBe(true);
    await rulesAlphaClick();

    // Switching to OffloadView while rule-alpha is in flight keeps rule-alpha disabled and blocks duplicate writes
    const offloadAlphaBtn = findOffloadActionButton(OffloadView(), offloadA.name)!;
    const offloadBetaBtn = findOffloadActionButton(OffloadView(), offloadB.name)!;
    expect(offloadAlphaBtn.props.disabled).toBe(true);
    expect(offloadBetaBtn.props.disabled).toBe(false);

    await (offloadAlphaBtn.props.onClick as () => Promise<void>)();
    expect(mutationCalls).toEqual([["Bridge.SetRuleEnabled", ruleA.id, false]]);

    // A different rule (rule-beta) can still be toggled from OffloadView
    const betaPending = (offloadBetaBtn.props.onClick as () => Promise<void>)();
    expect(findOffloadActionButton(OffloadView(), offloadB.name)!.props.disabled).toBe(true);
    await (offloadBetaBtn.props.onClick as () => Promise<void>)();
    expect(mutationCalls).toEqual([
      ["Bridge.SetRuleEnabled", ruleA.id, false],
      ["Bridge.SetRuleEnabled", ruleB.id, false],
    ]);

    // Resolve mutations out of order relative to snapshot completions:
    // alpha finishes mutation first (snap 1), beta finishes second (snap 2); snap 2 resolves before snap 1
    alphaMutation.resolve({ ...ruleA, enabled: false });
    await Promise.resolve();
    betaMutation.resolve({ ...ruleB, enabled: false });
    await Promise.resolve();

    const finalSnap = makeSnapshot({
      rules: [{ ...ruleA, enabled: false }, { ...ruleB, enabled: false }],
      offloads: [{ ...offloadA, enabled: false }, { ...offloadB, enabled: false }],
    });
    betaPostSnap.resolve(finalSnap);
    await betaPending;

    alphaPostSnap.resolve(
      makeSnapshot({
        rules: [{ ...ruleA, enabled: false }, ruleB],
        offloads: [{ ...offloadA, enabled: false }, offloadB],
      }),
    );
    await alphaPending;

    // Latest post-mutation snapshot stays in effect and both rules are re-enabled for future actions
    expect(snapshot.value.rules.map(r => r.enabled)).toEqual([false, false]);
    expect(findRuleActionButton(RulesView(), ruleA.id)!.props.disabled).toBe(false);
    expect(findOffloadActionButton(OffloadView(), offloadA.name)!.props.disabled).toBe(false);
    expect(findOffloadActionButton(OffloadView(), offloadB.name)!.props.disabled).toBe(false);
  });

  test("blocks duplicate writes across OffloadView -> RulesView and releases per-rule guard on failure", async () => {
    snapshot.value = makeSnapshot();

    const alphaMutation = createDeferred<Rule>();
    const mutationCalls: unknown[][] = [];

    mockBridge((method, ...args) => {
      if (method === "Bridge.SetRuleEnabled") {
        mutationCalls.push([method, ...args]);
        return alphaMutation.promise;
      }
      return Promise.reject(new Error(`unexpected ${method}`));
    });

    const offloadAlphaClick = findOffloadActionButton(OffloadView(), offloadA.name)!.props.onClick as () => Promise<void>;
    const pending = offloadAlphaClick();

    // Blocked in both OffloadView and RulesView
    expect(findOffloadActionButton(OffloadView(), offloadA.name)!.props.disabled).toBe(true);
    expect(findRuleActionButton(RulesView(), ruleA.id)!.props.disabled).toBe(true);
    await offloadAlphaClick();
    await (findRuleActionButton(RulesView(), ruleA.id)!.props.onClick as () => Promise<void>)();

    expect(mutationCalls).toEqual([["Bridge.SetRuleEnabled", ruleA.id, false]]);

    alphaMutation.reject(new Error("permission denied"));
    await pending;

    expect(renderer.renderToHtml(OffloadView())).toContain("Could not update the offload rule.");
    expect(findOffloadActionButton(OffloadView(), offloadA.name)!.props.disabled).toBe(false);
    expect(findRuleActionButton(RulesView(), ruleA.id)!.props.disabled).toBe(false);
  });
});

describe("RequestsView replay scoping, duplicate guard, and selectionRevision protection", () => {
  const reqA = makeRequest("req_A", "/v1/alpha");
  const reqB = makeRequest("req_B", "/v1/beta");

  function setupTwoRequests(onReplay: (id: string) => Promise<unknown>) {
    snapshot.value = {
      ...emptySnapshot,
      connected: true,
      requests: [reqA, reqB],
    };
    const replayCalls: string[] = [];
    mockBridge((method, ...args) => {
      if (method === "Bridge.GetRequest") {
        return Promise.resolve({ request: {} });
      }
      if (method === "Bridge.ReplayRequest") {
        const id = String(args[0]);
        replayCalls.push(id);
        return onReplay(id);
      }
      return Promise.reject(new Error(`unexpected ${method}`));
    });
    return replayCalls;
  }

  test("disables duplicate in-flight replay and displays outcome when selection stays unchanged", async () => {
    const replayDeferred = createDeferred<unknown>();
    const replayCalls = setupTwoRequests(() => replayDeferred.promise);

    await selectRequest(reqA.id);
    const replayBtn = findButtonByText(RequestsView(), "Replay")!;
    expect(replayBtn.props.disabled).toBe(false);

    const click = replayBtn.props.onClick as () => Promise<void>;
    const pending = click();

    expect(findButtonByText(RequestsView(), "Replay")!.props.disabled).toBe(true);
    await click();
    expect(replayCalls).toEqual([reqA.id]);

    replayDeferred.resolve({ replayed: reqA.id, status: 201 });
    await pending;

    expect(findButtonByText(RequestsView(), "Replay")!.props.disabled).toBe(false);
    expect(readInspectionStatusText()).toContain('"replayed": "req_A"');
  });

  test("switching A -> B -> A clears a settled replay result", async () => {
    setupTwoRequests(id => Promise.resolve({ replayed: id }));

    await selectRequest(reqA.id);
    await (findButtonByText(RequestsView(), "Replay")!.props.onClick as () => Promise<void>)();
    expect(readInspectionStatusText()).toContain('"replayed": "req_A"');

    await selectRequest(reqB.id);
    expect(readInspectionStatusText()).toBe("");

    await selectRequest(reqA.id);
    expect(readInspectionStatusText()).toBe("");
  });

  test("switching A -> B discards A's late replay resolve and late replay reject", async () => {
    const resolveCase = createDeferred<unknown>();
    const rejectCase = createDeferred<unknown>();
    let attempt = 0;
    setupTwoRequests(() => {
      attempt += 1;
      return attempt === 1 ? resolveCase.promise : rejectCase.promise;
    });

    // Late resolve while on B
    await selectRequest(reqA.id);
    const firstPending = (findButtonByText(RequestsView(), "Replay")!.props.onClick as () => Promise<void>)();
    await selectRequest(reqB.id);

    resolveCase.resolve({ replayed: "req_A_late" });
    await firstPending;
    expect(readInspectionStatusText()).toBe("");

    // Late reject while on B
    await selectRequest(reqA.id);
    const secondPending = (findButtonByText(RequestsView(), "Replay")!.props.onClick as () => Promise<void>)();
    await selectRequest(reqB.id);

    rejectCase.reject(new Error("upstream timeout"));
    await secondPending;
    expect(readInspectionStatusText()).toBe("");
  });

  test("switching A -> B -> A discards A's late resolve and late reject via monotonic selectionRevision", async () => {
    const firstResolve = createDeferred<unknown>();
    const secondReject = createDeferred<unknown>();
    const thirdResolve = createDeferred<unknown>();
    let attempt = 0;
    const replayCalls = setupTwoRequests(() => {
      attempt += 1;
      if (attempt === 1) return firstResolve.promise;
      if (attempt === 2) return secondReject.promise;
      return thirdResolve.promise;
    });

    // 1. Late resolve after A -> B -> A
    await selectRequest(reqA.id);
    const firstPending = (findButtonByText(RequestsView(), "Replay")!.props.onClick as () => Promise<void>)();
    await selectRequest(reqB.id);
    await selectRequest(reqA.id);

    // First replay for A is still in flight, so duplicate replay on A remains blocked
    expect(findButtonByText(RequestsView(), "Replay")!.props.disabled).toBe(true);
    await (findButtonByText(RequestsView(), "Replay")!.props.onClick as () => Promise<void>)();
    expect(replayCalls).toEqual([reqA.id]);

    firstResolve.resolve({ replayed: "stale_A_rev1" });
    await firstPending;

    expect(readInspectionStatusText()).toBe("");
    expect(findButtonByText(RequestsView(), "Replay")!.props.disabled).toBe(false);

    // 2. Late reject after A -> B -> A
    const secondPending = (findButtonByText(RequestsView(), "Replay")!.props.onClick as () => Promise<void>)();
    await selectRequest(reqB.id);
    await selectRequest(reqA.id);

    secondReject.reject(new Error("stale_A_rev3_error"));
    await secondPending;

    expect(readInspectionStatusText()).toBe("");
    expect(findButtonByText(RequestsView(), "Replay")!.props.disabled).toBe(false);

    // 3. Subsequent replay on current selection revision displays normally
    const thirdPending = (findButtonByText(RequestsView(), "Replay")!.props.onClick as () => Promise<void>)();
    thirdResolve.resolve({ replayed: "fresh_A_current" });
    await thirdPending;

    expect(readInspectionStatusText()).toContain('"replayed": "fresh_A_current"');
  });

  test("replaying A then switching to B and replaying B keeps B's result when A settles late", async () => {
    const replayA = createDeferred<unknown>();
    const replayB = createDeferred<unknown>();
    setupTwoRequests(id => (id === reqA.id ? replayA.promise : replayB.promise));

    await selectRequest(reqA.id);
    const pendingA = (findButtonByText(RequestsView(), "Replay")!.props.onClick as () => Promise<void>)();

    await selectRequest(reqB.id);
    expect(findButtonByText(RequestsView(), "Replay")!.props.disabled).toBe(false);
    const pendingB = (findButtonByText(RequestsView(), "Replay")!.props.onClick as () => Promise<void>)();

    replayB.resolve({ replayed: "req_B_ok" });
    await pendingB;
    expect(readInspectionStatusText()).toContain('"replayed": "req_B_ok"');

    replayA.reject(new Error("late A error"));
    await pendingA;
    expect(readInspectionStatusText()).toContain('"replayed": "req_B_ok"');
  });
});
