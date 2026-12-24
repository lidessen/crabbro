import test from "node:test";
import assert from "node:assert/strict";
import { runQuotaProbe, runListResetCoupons, runRedeemResetCoupon } from "./testing.mjs";

test("runQuotaProbe passes through sanitized reset summary fields", async () => {
  const plugin = {
    providers: {
      partner: {
        async probeQuota(ctx) {
          assert.equal(ctx.target.providerId, "partner");
          return {
            planTier: "pro",
            resets: [
              { scope: "fiveHour", expiresAt: "2026-12-25T10:00:00Z" },
              { scope: "channel:burst", expiresAt: "2026-12-26T10:00:00Z" },
            ],
            resetsRemaining: 2,
            soonestResetExpiry: "2026-12-25T10:00:00Z",
            resetListError: "",
          };
        },
      },
    },
  };

  const result = await runQuotaProbe(plugin, "partner", {
    target: { providerId: "partner", planId: "p1", credentialRef: "c1", protocol: "openai-chat", baseUrl: "https://partner.example", model: "" },
    fetch: async () => ({ status: 200, body: "{}" }),
  });

  assert.equal(result.resetsRemaining, 2);
  assert.equal(result.soonestResetExpiry, "2026-12-25T10:00:00Z");
  assert.equal(result.resets.length, 2);
  assert.equal(result.resets[1].scope, "channel:burst");
});

test("runListResetCoupons and runRedeemResetCoupon dispatch with target, coupon, requestId, and fetch", async () => {
  const calls = [];
  const plugin = {
    providers: {
      partner: {
        async listResetCoupons(ctx) {
          calls.push(["list", ctx.target.providerId]);
          const res = await ctx.fetch("/resets/list");
          return res.data.coupons;
        },
        async redeemResetCoupon(ctx) {
          calls.push(["redeem", ctx.coupon.recordId, ctx.requestId]);
          const res = await ctx.fetch("/resets/use", {
            method: "POST",
            body: JSON.stringify({ recordId: ctx.coupon.recordId, requestId: ctx.requestId }),
          });
          return { redeemed: Boolean(res.data && res.data.ok) };
        },
      },
    },
  };

  const target = { providerId: "partner", planId: "p1", credentialRef: "c1", protocol: "openai-chat", baseUrl: "https://partner.example", model: "" };
  const largeId = "9007199254740993";
  const coupons = await runListResetCoupons(plugin, "partner", {
    target,
    fetch: async (url) => {
      assert.equal(url, "/resets/list");
      return { status: 200, body: "{}", data: { coupons: [{ scope: "weekly", recordId: largeId, grantType: "DIRECT" }] } };
    },
  });
  assert.deepEqual(coupons, [{ scope: "weekly", recordId: largeId, grantType: "DIRECT" }]);

  const reqId = "123e4567-e89b-42d3-a456-426614174000";
  const redeemed = await runRedeemResetCoupon(plugin, "partner", {
    target,
    coupon: coupons[0],
    requestId: reqId,
    fetch: async (url, opts) => {
      assert.equal(url, "/resets/use");
      assert.equal(opts.method, "POST");
      assert.deepEqual(JSON.parse(opts.body), { recordId: largeId, requestId: reqId });
      return { status: 200, body: "{}", data: { ok: true } };
    },
  });
  assert.deepEqual(redeemed, { redeemed: true });
  assert.deepEqual(calls, [
    ["list", "partner"],
    ["redeem", largeId, reqId],
  ]);
});

test("testing helpers fail explicitly when hooks are missing", async () => {
  const empty = { providers: { partner: {} } };
  await assert.rejects(() => runQuotaProbe(empty, "partner", {}), /unknown provider probeQuota hook/);
  await assert.rejects(() => runListResetCoupons(empty, "partner", {}), /unknown provider listResetCoupons hook/);
  await assert.rejects(() => runRedeemResetCoupon(empty, "partner", {}), /unknown provider redeemResetCoupon hook/);
});
