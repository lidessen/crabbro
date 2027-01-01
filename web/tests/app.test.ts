import { readFileSync } from "node:fs";
import { describe, expect, test } from "bun:test";
import { filteredRequests, selectedRequestId, toggleRule } from "../src/data";
import { parseRecording } from "../src/bridge";
import { trafficFromRequest } from "../src/traffic";

const demo = {
  requests: [{ id: "demo-2", method: "GET", url: "/models", status: 200, startedAt: "", durationMs: 42 }],
  rules: [{ id: "demo-rule", enabled: true, priority: 10 }],
};

describe("application state", () => {
  test("filters requests by method, URL, and status and updates selection", () => {
    const results = filteredRequests(demo.requests, "models");
    expect(results).toHaveLength(1);
    selectedRequestId.value = results[0].id;
    expect(selectedRequestId.value).toBe("demo-2");
  });

  test("toggles a rule without mutating the original", () => {
    const updated = toggleRule(demo.rules, "demo-rule");
    expect(updated[0].enabled).toBe(false);
    expect(demo.rules[0].enabled).toBe(true);
  });
});

test("recording responses require a confirmed session ID", () => {
  expect(parseRecording('{"recording":true,"id":"session"}')).toEqual({ recording: true, id: "session" });
  expect(parseRecording('{"recording":false,"id":""}')).toEqual({ recording: false, id: "" });
  for (const invalid of ["bad", '{"recording":true,"id":""}', '{"recording":false,"id":"session"}']) {
    expect(() => parseRecording(invalid)).toThrow();
  }
});

test("traffic uses recorded entry and attempt evidence", () => {
  const row = trafficFromRequest({
    id: "request", method: "POST", url: "/messages", status: 200,
    startedAt: "2026-12-23T12:00:00Z", durationMs: 100, kind: "proxy",
    offloadAttempts: [{ ruleId: "route", outcome: "forwarded" }],
  });
  expect(row.proxy).toBe(true);
  expect(row.gateway).toBe(true);
  expect(row.offload).toBe(true);
  expect(row.hops).toEqual([]);
});

test("reference data remains dev-only and is not imported by the production entry", () => {
  const main = readFileSync(new URL("../src/main.tsx", import.meta.url), "utf8");
  expect(main).not.toContain("reference-data");
  const requests = readFileSync(new URL("../src/blocks/requests-view.tsx", import.meta.url), "utf8");
  expect(requests).toContain("import.meta.env.DEV");
  expect(requests).toContain('import("../reference-data")');
});
