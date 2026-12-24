import type {
  Plugin,
  ProviderManifestSpec,
  ProviderQuotaResult,
  ProviderResetCoupon,
  ProviderResetCouponSummary,
  ProviderResetListContext,
  ProviderResetRedeemContext,
  ProviderResetRedeemResult,
} from "./index";

const summary: ProviderResetCouponSummary = {
  scope: "fiveHour",
  expiresAt: "2026-12-25T10:00:00Z",
};

const badSummaryWithID: ProviderResetCouponSummary = {
  scope: "fiveHour",
  // @ts-expect-error recordId must never appear in ProviderResetCouponSummary
  recordId: "priv-1",
};

const badSummaryWithGrant: ProviderResetCouponSummary = {
  scope: "fiveHour",
  // @ts-expect-error grantType must never appear in ProviderResetCouponSummary
  grantType: "PROMO",
};

const badCouponWithNumericID: ProviderResetCoupon = {
  scope: "fiveHour",
  // @ts-expect-error recordId must be a string to preserve >53-bit IDs
  recordId: 42,
};

const quota: ProviderQuotaResult = {
  planTier: "pro",
  resets: [summary],
  resetsRemaining: 1,
  soonestResetExpiry: "2026-12-25T10:00:00Z",
  resetListError: "primary: HTTP 503",
};

const manifest: ProviderManifestSpec = {
  id: "partner",
  displayName: "Partner",
  authMethods: [{ kind: "api-key" }],
  supportedResetScopes: ["fiveHour", "weekly", "channel:burst"],
  hasQuotaProbe: true,
};

const plugin: Plugin = {
  providers: {
    partner: {
      async probeQuota() {
        return quota;
      },
      async listResetCoupons(ctx: ProviderResetListContext): Promise<ProviderResetCoupon[]> {
        await ctx.fetch("/resets/list");
        return [{ scope: "fiveHour", recordId: "7001", grantType: "DIRECT", expiresAt: Date.now() }];
      },
      async redeemResetCoupon(ctx: ProviderResetRedeemContext): Promise<ProviderResetRedeemResult> {
        const reqId: string = ctx.requestId;
        await ctx.fetch("/resets/use", {
          method: "POST",
          body: JSON.stringify({ recordId: ctx.coupon.recordId, requestId: reqId }),
        });
        return { redeemed: true };
      },
    },
  },
};

void badSummaryWithID;
void badSummaryWithGrant;
void badCouponWithNumericID;
void manifest;
void plugin;
