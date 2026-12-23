import { describe,expect,test } from "bun:test";
import { activeView,filteredRequests,selectedRequestId,toggleRule,type View } from "../src/data";
const demo = {requests:[{id:"demo-2",method:"GET",url:"/models",status:200,startedAt:"",durationMs:42}],rules:[{id:"demo-rule",enabled:true,priority:10}]};
describe("application state",() => {
 test("starts on requests",() => { expect(activeView.value).toBe("requests"); });
 test("switches destinations",() => { for (const v of ["requests","gateway","rules","daemon"] as View[]) { activeView.value=v; expect(activeView.value).toBe(v); } });
 test("filters and selects requests",() => { const results=filteredRequests(demo.requests,"models"); expect(results.length).toBe(1); selectedRequestId.value=results[0].id; expect(selectedRequestId.value).toBe("demo-2"); });
 test("toggles a rule without mutating the original",() => { const updated=toggleRule(demo.rules,"demo-rule"); expect(updated[0].enabled).toBe(false); expect(demo.rules[0].enabled).toBe(true); });
});

import { parseRecording } from "../src/bridge";
import { trafficFromRequest } from "../src/traffic";
test("recording responses require a confirmed session ID", () => {
  expect(parseRecording('{"recording":true,"id":"session"}')).toEqual({recording:true,id:"session"});
  expect(parseRecording('{"recording":false,"id":""}')).toEqual({recording:false,id:""});
  for (const invalid of ["bad", '{"recording":true,"id":""}', '{"recording":false,"id":"session"}']) {
    expect(() => parseRecording(invalid)).toThrow();
  }
});
test("traffic uses recorded entry and attempt evidence", () => {
  const row = trafficFromRequest({id:"request",method:"POST",url:"/messages",status:200,
    startedAt:"2026-12-23T12:00:00Z",durationMs:100,kind:"proxy",
    offloadAttempts:[{ruleId:"route",outcome:"forwarded"}]});
  expect(row.proxy).toBe(true);
  expect(row.gateway).toBe(true);
  expect(row.offload).toBe(true);
  expect(row.hops).toEqual([]);
});
