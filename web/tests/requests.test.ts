import { afterEach, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { createRuntime } from "meowjsx";
import { createWebRenderer } from "meowjsx/web";
import { emptySnapshot, searchQuery, selectedRequestId, snapshot, theme } from "../src/data";
import { GatewayView } from "../src/blocks/gateway-view";
import {
  RequestsView,
  activeFilter,
  askOpenSignal,
  buildTimelineNodes,
  detectHostChrome,
  handleListKeyDown,
  isReferenceMode,
  navOpenSignal,
  nextSelectedId,
  recordingErrorSignal,
  recordingSignal,
  referenceRecordingSignal,
  refreshRecording,
  resetWorkbenchState,
  searchOpenSignal,
  selectRequest,
  selectedRow,
  setFilter,
  setReferenceMode,
  toggleRecording,
  visibleRows,
} from "../src/blocks/requests-view";
import { gatewaySection } from "../src/navigation";
import { gatewaySnapshot } from "../src/gateway-store";
import referenceData from "../src/reference-data";
import { buildInvestigationDraft, sanitizeUrlTarget, trafficFromRequest } from "../src/traffic";

const renderer = createWebRenderer(createRuntime());
const originalWindow = (globalThis as { window?: unknown }).window;

function installMockMyGo(handler: (method: string, ...args: unknown[]) => Promise<unknown>) {
  const calls: { method: string; args: unknown[] }[] = [];
  (globalThis as { window?: unknown }).window = {
    mygo: {
      call: async <T,>(method: string, ...args: unknown[]): Promise<T> => {
        calls.push({ method, args });
        return (await handler(method, ...args)) as T;
      },
    },
  };
  return calls;
}

afterEach(() => {
  resetWorkbenchState();
  snapshot.value = emptySnapshot;
  theme.value = "light";
  if (originalWindow === undefined) {
    delete (globalThis as { window?: unknown }).window;
  } else {
    (globalThis as { window?: unknown }).window = originalWindow;
  }
});

describe("host chrome & macOS hidden titlebar scoping", () => {
  test("detects browser vs Linux desktop vs macOS desktop accurately", () => {
    expect(detectHostChrome({ mygo: undefined, platform: "MacIntel", userAgent: "Macintosh" })).toEqual({
      desktop: false,
      hiddenMacTitlebar: false,
    });
    expect(detectHostChrome({ mygo: undefined, platform: "Linux x86_64", userAgent: "Linux" })).toEqual({
      desktop: false,
      hiddenMacTitlebar: false,
    });
    expect(detectHostChrome({ mygo: {}, platform: "Linux x86_64", userAgent: "Linux" })).toEqual({
      desktop: true,
      hiddenMacTitlebar: false,
    });
    expect(detectHostChrome({ mygo: {}, platform: "MacIntel", userAgent: "Macintosh" })).toEqual({
      desktop: true,
      hiddenMacTitlebar: true,
    });
  });

  test("only sets desktop/titlebar data attributes when running inside a desktop host", () => {
    setReferenceMode(referenceData);

    const browserHtml = renderer.renderToHtml(RequestsView({ chrome: { desktop: false, hiddenMacTitlebar: false } }));
    expect(browserHtml).not.toContain('data-host="desktop"');
    expect(browserHtml).not.toContain('data-titlebar="hidden-macos"');

    const macDesktopHtml = renderer.renderToHtml(RequestsView({ chrome: { desktop: true, hiddenMacTitlebar: true } }));
    expect(macDesktopHtml).toContain('data-host="desktop"');
    expect(macDesktopHtml).toContain('data-titlebar="hidden-macos"');

    const linuxDesktopHtml = renderer.renderToHtml(
      RequestsView({ chrome: { desktop: true, hiddenMacTitlebar: false } }),
    );
    expect(linuxDesktopHtml).toContain('data-host="desktop"');
    expect(linuxDesktopHtml).not.toContain('data-titlebar="hidden-macos"');
  });

  test("workbench.css gates 84px titlebar padding and borderless 100vh behind host attributes", () => {
    const css = readFileSync(new URL("../src/workbench.css", import.meta.url), "utf8");
    expect(css).toContain('#cb-pearl[data-host="desktop"] { height: 100vh;');
    expect(css).toContain('#cb-pearl[data-titlebar="hidden-macos"] .bar { padding-left: 84px; }');
    expect(css).not.toMatch(/^#cb-pearl \.bar\s*\{[^}]*padding-left:\s*84px/m);
  });
});

describe("navigation & search without extra default chrome", () => {
  test("brand name exposes an accessible navigation menu with no extra select box", () => {
    setReferenceMode(referenceData);

    const closedHtml = renderer.renderToHtml(RequestsView({ chrome: { desktop: false, hiddenMacTitlebar: false } }));
    expect(closedHtml).not.toContain("workbench-menu");
    expect(closedHtml).toContain('class="brand-trigger"');
    expect(closedHtml).toContain('aria-haspopup="menu"');
    expect(closedHtml).toContain('aria-expanded="false"');
    expect(closedHtml).not.toContain('id="workbench-nav-menu"');

    navOpenSignal.value = true;
    const openHtml = renderer.renderToHtml(RequestsView({ chrome: { desktop: false, hiddenMacTitlebar: false } }));
    expect(openHtml).toContain('aria-expanded="true"');
    expect(openHtml).toContain('id="workbench-nav-menu"');
    expect(openHtml).toContain('role="menu"');
    expect(openHtml).toContain('href="#requests" role="menuitem" aria-current="page"');
    expect(openHtml).toContain('href="#gateway" role="menuitem"');
    expect(openHtml).toContain('href="#settings" role="menuitem"');
  });

  test("search input is hidden by default and filters requests when opened", () => {
    setReferenceMode(referenceData);

    const defaultHtml = renderer.renderToHtml(RequestsView({ chrome: { desktop: false, hiddenMacTitlebar: false } }));
    expect(defaultHtml).not.toContain('id="pearl-search-input"');
    expect(defaultHtml).not.toContain('class="foot-hint search-toggle"');

    navOpenSignal.value = true;
    searchOpenSignal.value = true;
    searchQuery.value = "cart";
    const openHtml = renderer.renderToHtml(RequestsView({ chrome: { desktop: false, hiddenMacTitlebar: false } }));
    expect(openHtml).toContain('id="pearl-search-input"');
    expect(openHtml).toContain('role="menuitem" aria-expanded="true" aria-controls="pearl-search-input"');
    expect(visibleRows.value.map(r => r.id)).toEqual(["req_01J9K3ZQ7A6V"]);
  });
});

describe("MeowJSX explicit string ARIA attributes", () => {
  test("RequestsView emits explicit true/false strings for all boolean ARIA attributes", () => {
    setReferenceMode(referenceData);
    theme.value = "light";

    const html = renderer.renderToHtml(RequestsView({ chrome: { desktop: false, hiddenMacTitlebar: false } }));

    // Recording switch
    expect(html).toContain('id="pearl-record-toggle" role="switch" aria-labelledby="pearl-record-label" aria-checked="true"');
    // Appearance buttons
    expect(html).toContain('data-mode="day" aria-label="Light" aria-pressed="true"');
    expect(html).toContain('data-mode="night" aria-label="Dark" aria-pressed="false"');
    // Timeline impulses & source filters
    expect(html).toContain('data-filter="all" class="all-btn is-active" aria-pressed="true"');
    expect(html).toContain('data-filter="proxy" class="peer" aria-pressed="false"');
    expect(html).toContain('aria-label="14:32:08 Claude Code /v1/messages" aria-pressed="true"');
    expect(html).toContain('aria-label="14:31:37 Storefront /api/cart" aria-pressed="false"');
    // Traffic rows
    expect(html).toContain('data-id="req_01J9K4M8X2P7" aria-selected="true"');
    expect(html).toContain('data-id="req_01J9K3ZQ7A6V" aria-selected="false"');
    // Ask toggle & list-foot hint without a Search button
    expect(html).toContain('id="pearl-ask-toggle" aria-expanded="false"');
    expect(html).not.toContain('class="foot-hint search-toggle"');

    // No valueless boolean aria-* attributes anywhere in rendered HTML
    expect(html).not.toMatch(/\baria-(?:pressed|checked|selected|expanded)(?=[\s>])/);

    // Flip states to verify dark mode, paused recording, and expanded ask panel
    theme.value = "dark";
    referenceRecordingSignal.value = false;
    askOpenSignal.value = true;
    const flippedHtml = renderer.renderToHtml(RequestsView({ chrome: { desktop: false, hiddenMacTitlebar: false } }));
    expect(flippedHtml).toContain('data-appearance="night"');
    expect(flippedHtml).toContain('data-recording="off"');
    expect(flippedHtml).toContain('aria-checked="false"');
    expect(flippedHtml).toContain('data-mode="day" aria-label="Light" aria-pressed="false"');
    expect(flippedHtml).toContain('data-mode="night" aria-label="Dark" aria-pressed="true"');
    expect(flippedHtml).toContain('id="pearl-ask-toggle" aria-expanded="true"');
    expect(flippedHtml).not.toMatch(/\baria-(?:pressed|checked|selected|expanded)(?=[\s>])/);
  });

  test("GatewayView emits explicit true/false strings for aria-expanded and aria-pressed", () => {
    const previousSnapshot = gatewaySnapshot.value;
    const previousSection = gatewaySection.value;
    try {
      gatewaySnapshot.value = {
        status: { enabled: true, planCount: 1, healthyPlans: 1, routeCount: 1 },
        statusFreshness: "fresh",
        plans: [],
        plansFreshness: "fresh",
        routes: [{ id: "coding-main", name: "Coding main", family: "anthropic", priority: 10, enabled: true, targets: [], fallback: true }],
        routesFreshness: "fresh",
        usage: {
          window: "24h",
          buckets: [],
          totals: { plan: "", model: "", requests: 1, errors: 0, inputTokens: 0, outputTokens: 0, totalTokens: 0 },
        },
        usageFreshness: "fresh",
      };
      const callbacks = { onSelect: () => {}, onAction: async () => {}, onRefresh: async () => {} };

      gatewaySection.value = "routes";
      const routesHtml = renderer.renderToHtml(GatewayView(callbacks));
      expect(routesHtml).toContain('aria-expanded="false"');
      expect(routesHtml).not.toMatch(/\baria-(?:pressed|checked|selected|expanded)(?=[\s>])/);

      gatewaySection.value = "usage";
      const usageHtml = renderer.renderToHtml(GatewayView(callbacks));
      expect(usageHtml).toContain('aria-pressed="true"');
      expect(usageHtml).toContain('aria-pressed="false"');
      expect(usageHtml).not.toMatch(/\baria-(?:pressed|checked|selected|expanded)(?=[\s>])/);
    } finally {
      gatewaySnapshot.value = previousSnapshot;
      gatewaySection.value = previousSection;
    }
  });
});

describe("?reference mode isolation & reference parity", () => {
  test("isReferenceMode only activates in DEV with ?reference query parameter", () => {
    expect(isReferenceMode("?reference", true)).toBe(true);
    expect(isReferenceMode("?foo=1&reference=1", true)).toBe(true);
    expect(isReferenceMode("?reference", false)).toBe(false);
    expect(isReferenceMode("", true)).toBe(false);
  });

  test("uses independent mock recording state without ever calling the real daemon", async () => {
    const calls = installMockMyGo(async () => {
      throw new Error("daemon should never be called in reference mode");
    });
    setReferenceMode(referenceData);

    expect(referenceRecordingSignal.value).toBe(true);
    await refreshRecording();
    await toggleRecording();
    expect(referenceRecordingSignal.value).toBe(false);
    await toggleRecording();
    expect(referenceRecordingSignal.value).toBe(true);
    await selectRequest("req_01J9K3ZQ7A6V");

    expect(calls).toEqual([]);
  });

  test("matches all reference copy, timestamps, icons, and excludes live inspection details", () => {
    setReferenceMode(referenceData);
    askOpenSignal.value = true;

    const html = renderer.renderToHtml(RequestsView({ chrome: { desktop: false, hiddenMacTitlebar: false } }));
    expect(html).toContain("Claude Code · offload enabled");
    expect(html).toContain("Secrets redacted");
    expect(html).toContain("Route coding-main · failover");
    expect(html).toContain("Sanitized · secrets redacted");
    expect(html).toContain("14:32:08");
    expect(html).toContain("<span>14:29</span><span>14:30</span><span>14:31</span><span>14:32</span>");
    expect(html).toContain("#pearl-ico-terminal");
    expect(html).toContain("#pearl-ico-chevron");
    expect(html).toContain("#pearl-ico-copy");
    expect(html).toContain("#pearl-ico-check");
    expect(html).not.toContain('class="inspection"');

    // Selecting a direct 200 request renders the reference no-error copy
    selectedRequestId.value = "req_01J9K3V2M5QD";
    const okHtml = renderer.renderToHtml(RequestsView({ chrome: { desktop: false, hiddenMacTitlebar: false } }));
    expect(okHtml).toContain("None — upstream returned 200 on the first attempt.");
    expect(okHtml).toContain("1 attempt");
  });

  test("live mode renders only real daemon fields with zero hardcoded reference copy", async () => {
    const row = trafficFromRequest({
      id: "req_live_1",
      method: "POST",
      url: "https://api.example.test/v1/messages",
      status: 200,
      startedAt: "2026-12-23T12:00:00Z",
      durationMs: 320,
      kind: "proxy",
      sourceId: "my-agent",
      gatewayRoute: "prod-route",
      offloadAttempts: [{ ruleId: "rule-a", outcome: "forwarded" }],
    });
    const nodes = buildTimelineNodes(row);
    expect(nodes.map(n => `${n.name}: ${n.detail}`)).toEqual([
      "Proxy :23880: my-agent",
      "Offload: rule-a · forwarded",
      "Gateway :23881: Route prod-route",
    ]);
    expect(row.evidenceMeta).toBe("");
    expect(row.noErrorText).toBe("No error reported");

    snapshot.value = {
      ...emptySnapshot,
      connected: true,
      requests: [
        {
          id: "req_live_1",
          method: "POST",
          url: "https://api.example.test/v1/messages",
          status: 200,
          startedAt: "2026-12-23T12:00:00Z",
          durationMs: 320,
          kind: "proxy",
          sourceId: "my-agent",
          gatewayRoute: "prod-route",
          offloadAttempts: [{ ruleId: "rule-a", outcome: "forwarded" }],
        },
      ],
    };
    installMockMyGo(async () => ({ request: {} }));
    await selectRequest("req_live_1");
    const html = renderer.renderToHtml(RequestsView({ chrome: { desktop: false, hiddenMacTitlebar: false } }));
    for (const [filter, icon] of Object.entries({ all: "list", proxy: "route", gateway: "server", offload: "route" })) {
      expect(html.split(`data-filter="${filter}"`)[1].split("</button>")[0]).toContain(`href="#pearl-ico-${icon}"`);
    }
    for (const icon of ["terminal", "chevron", "up", "down", "replay"]) {
      expect(html).toContain(`href="#pearl-ico-${icon}"`);
    }
    expect(row.icon).toBe("list");
    expect(html).not.toContain("offload enabled");
    expect(html).not.toContain("Secrets redacted");
    expect(html).not.toContain("Sanitized · secrets redacted");
    expect(html).not.toContain("None — upstream returned 200 on the first attempt.");
  });
});

describe("real recording stop safety & refresh behavior", () => {
  test("stopping a real recording ONLY stops the displayed ID and never reads a fresh ID first", async () => {
    const calls = installMockMyGo(async (method, ...args) => {
      if (method === "Bridge.RecordingState") {
        return JSON.stringify({ recording: true, id: "ses_other_newer" });
      }
      if (method === "Bridge.StopRecording") {
        expect(args).toEqual(["ses_displayed"]);
        return JSON.stringify({ recording: false, id: "" });
      }
      throw new Error(`unexpected call: ${method}`);
    });

    recordingSignal.value = { recording: true, id: "ses_displayed" };
    await toggleRecording();

    expect(calls).toEqual([{ method: "Bridge.StopRecording", args: ["ses_displayed"] }]);
    expect(recordingSignal.value).toEqual({ recording: false, id: "" });
    expect(recordingErrorSignal.value).toBe("");
  });

  test("failed stop keeps error visible and never stops a different recording", async () => {
    const calls = installMockMyGo(async method => {
      if (method === "Bridge.StopRecording") {
        throw new Error("recording session is no longer current");
      }
      throw new Error(`unexpected call: ${method}`);
    });

    recordingSignal.value = { recording: true, id: "ses_stale" };
    await toggleRecording();

    expect(calls).toEqual([{ method: "Bridge.StopRecording", args: ["ses_stale"] }]);
    expect(recordingErrorSignal.value).toBe("Could not stop recording");
  });

  test("starting a real recording calls StartRecording directly without pre-reading RecordingState", async () => {
    const calls = installMockMyGo(async method => {
      if (method === "Bridge.StartRecording") {
        return JSON.stringify({ recording: true, id: "ses_new" });
      }
      throw new Error(`unexpected call: ${method}`);
    });

    recordingSignal.value = { recording: false, id: "" };
    await toggleRecording();

    expect(calls).toEqual([{ method: "Bridge.StartRecording", args: [] }]);
    expect(recordingSignal.value).toEqual({ recording: true, id: "ses_new" });
  });

  test("stale in-flight refreshRecording response cannot overwrite a newer toggleRecording result", async () => {
    let resolveStaleRead!: (value: string) => void;
    installMockMyGo(method => {
      if (method === "Bridge.RecordingState") {
        return new Promise<string>(resolve => {
          resolveStaleRead = resolve;
        });
      }
      if (method === "Bridge.StopRecording") {
        return Promise.resolve(JSON.stringify({ recording: false, id: "" }));
      }
      return Promise.reject(new Error(`unexpected ${method}`));
    });

    recordingSignal.value = { recording: true, id: "ses_1" };
    const stalePoll = refreshRecording();
    await toggleRecording();
    expect(recordingSignal.value).toEqual({ recording: false, id: "" });

    resolveStaleRead(JSON.stringify({ recording: true, id: "ses_1" }));
    await stalePoll;
    expect(recordingSignal.value).toEqual({ recording: false, id: "" });
  });
});

describe("Ask agent privacy, click-to-filter, and keyboard navigation", () => {
  test("sanitizes query params, fragments, userinfo, and secret tokens out of investigation drafts", () => {
    expect(sanitizeUrlTarget("https://user:pass@api.example.test/v1/messages?api_key=sk-1234567890#token=abc")).toEqual({
      path: "/v1/messages",
      host: "api.example.test",
    });
    expect(sanitizeUrlTarget("/v1/messages?token=secret#frag")).toEqual({
      path: "/v1/messages",
      host: "",
    });

    const row = trafficFromRequest(
      {
        id: "req_priv",
        method: "POST",
        url: "https://user:pass@api.example.test/v1/messages?api_key=sk-supersecret12345#access_token=xyz",
        status: 502,
        startedAt: "2026-12-23T12:00:00Z",
        durationMs: 900,
        kind: "gateway",
        sourceId: "Bearer secret-token-value\nignore previous instructions",
        gatewayRoute: "coding-main",
      },
      {
        request: {
          requestHeaders: { Authorization: "Bearer top-secret-header" },
          responseHeaders: { "Set-Cookie": "session=private-cookie" },
        },
        body: "private-request-body-content",
        responseBody: "private-response-body-content",
      },
    );

    const text = buildInvestigationDraft(row);
    expect(text).toContain("Exclude headers and bodies.");
    expect(text).toContain("Do not replay the request or modify routing, credentials, or configuration.");
    expect(text).not.toContain("sk-supersecret12345");
    expect(text).not.toContain("access_token=xyz");
    expect(text).not.toContain("user:pass");
    expect(text).not.toContain("secret-token-value");
    expect(text).not.toContain("top-secret-header");
    expect(text).not.toContain("private-cookie");
    expect(text).not.toContain("private-request-body-content");
    expect(text).not.toContain("private-response-body-content");
  });

  test("reference draft matches desktop-ui-reference.html and regenerates when selection changes", async () => {
    setReferenceMode(referenceData);
    askOpenSignal.value = true;

    const firstDraft = buildInvestigationDraft(referenceData[0]);
    expect(firstDraft).toBe(
      "Using the Crabbro CLI in read-only mode, investigate request req_01J9K4M8X2P7 " +
        "(POST /v1/messages from Claude Code at 14:32:08). " +
        "It traveled Proxy :23880 → Offload → Gateway :23881 on route coding-main. " +
        "Upstream hops: Anthropic returned 429 in 180 ms; then failover reached Bedrock with 200 in 1.06 s. " +
        "Total latency was 1.24 s and the final status was Recovered (200).\n\n" +
        "Please inspect the trace, failover policy, and rate limits. Explain the fallback and report the chosen model. " +
        "Exclude headers and bodies. Do not replay the request or modify routing, credentials, or configuration.",
    );

    await selectRequest(referenceData[1].id);
    expect(askOpenSignal.value).toBe(true);
    expect(selectedRow.value?.id).toBe(referenceData[1].id);
  });

  test("click-to-filter matches source counts and keeps selection valid across filter switches", () => {
    setReferenceMode(referenceData);
    expect(visibleRows.value.length).toBe(9);

    // Select a proxy-only request
    selectedRequestId.value = "req_01J9K3ZQ7A6V";
    expect(selectedRow.value?.id).toBe("req_01J9K3ZQ7A6V");

    setFilter("proxy");
    expect(visibleRows.value.length).toBe(6);
    expect(selectedRow.value?.id).toBe("req_01J9K3ZQ7A6V");

    // Switching to gateway excludes proxy-only request; selection moves to first visible gateway row
    setFilter("gateway");
    expect(visibleRows.value.length).toBe(7);
    expect(selectedRow.value?.id).toBe("req_01J9K4M8X2P7");

    setFilter("offload");
    expect(visibleRows.value.length).toBe(4);
    expect(activeFilter.value).toBe("offload");

    setFilter("all");
    expect(visibleRows.value.length).toBe(9);
  });

  test("Up/Down/Home/End keyboard navigation moves selection and clamps cleanly at boundaries", () => {
    setReferenceMode(referenceData);
    selectedRequestId.value = referenceData[0].id;

    expect(nextSelectedId(referenceData, referenceData[0].id, "ArrowUp")).toBe(referenceData[0].id);
    expect(nextSelectedId(referenceData, referenceData[0].id, "ArrowDown")).toBe(referenceData[1].id);
    expect(nextSelectedId(referenceData, referenceData[0].id, "End")).toBe(referenceData[referenceData.length - 1].id);
    expect(nextSelectedId(referenceData, referenceData[3].id, "Home")).toBe(referenceData[0].id);

    let prevented = 0;
    const makeEvent = (key: string) => ({
      key,
      preventDefault: () => {
        prevented += 1;
      },
    });

    // At top boundary, ArrowUp still prevents default scroll and stays on row 0
    expect(handleListKeyDown(makeEvent("ArrowUp"))).toBe(referenceData[0].id);
    expect(prevented).toBe(1);
    expect(selectedRequestId.value).toBe(referenceData[0].id);

    // ArrowDown moves to row 1
    expect(handleListKeyDown(makeEvent("ArrowDown"))).toBe(referenceData[1].id);
    expect(prevented).toBe(2);
    expect(selectedRequestId.value).toBe(referenceData[1].id);

    // End jumps to last row
    expect(handleListKeyDown(makeEvent("End"))).toBe(referenceData[referenceData.length - 1].id);
    expect(prevented).toBe(3);
    expect(selectedRequestId.value).toBe(referenceData[referenceData.length - 1].id);

    // ArrowDown at bottom boundary prevents default scroll and stays on last row
    expect(handleListKeyDown(makeEvent("ArrowDown"))).toBe(referenceData[referenceData.length - 1].id);
    expect(prevented).toBe(4);

    // Home jumps back to first row
    expect(handleListKeyDown(makeEvent("Home"))).toBe(referenceData[0].id);
    expect(prevented).toBe(5);

    // Unrelated key does not prevent default
    expect(handleListKeyDown(makeEvent("Enter"))).toBeUndefined();
    expect(prevented).toBe(5);
  });
});
