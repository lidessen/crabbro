import { describe,expect,test } from "bun:test";
import { activeView,demo,filteredRequests,selectedRequestId,toggleRule,type View } from "../src/data";
describe("application state",() => {
 test("starts on requests",() => { expect(activeView.value).toBe("requests"); });
 test("switches destinations",() => { for (const v of ["requests","gateway","rules","daemon"] as View[]) { activeView.value=v; expect(activeView.value).toBe(v); } });
 test("filters and selects requests",() => { const results=filteredRequests(demo.requests,"models"); expect(results.length).toBe(1); selectedRequestId.value=results[0].id; expect(selectedRequestId.value).toBe("demo-2"); });
 test("toggles a rule without mutating the original",() => { const updated=toggleRule(demo.rules,"demo-rule"); expect(updated[0].enabled).toBe(false); expect(demo.rules[0].enabled).toBe(true); });
});
