// runHook evaluates a plugin in-process. It does not start the daemon.
export async function runHook(plugin, fixture, phase) {
  const ctx = {
    config: {},
    secrets: {},
    request: fixture && fixture.request,
    response: fixture && fixture.response,
    frame: fixture && fixture.frame,
    decision: { ask: async () => ({}) },
    history: { list: async () => [], get: async () => null },
    net: { fetch: async () => { throw new Error("net is brokered"); } },
    fs: { read: async () => { throw new Error("fs is brokered"); }, write: async () => { throw new Error("fs is brokered"); } },
  };
  const hook = plugin.hooks && plugin.hooks[phase];
  if (!hook) return { match: false, actions: [] };
  return hook(ctx);
}

// runQuotaProbe dispatches a provider's probeQuota handler in-process.
export async function runQuotaProbe(plugin, providerId, ctx) {
  const fn = plugin && plugin.providers && plugin.providers[providerId] && plugin.providers[providerId].probeQuota;
  if (typeof fn !== "function") throw new Error("unknown provider probeQuota hook");
  return fn(ctx);
}

// runListResetCoupons dispatches a provider's listResetCoupons handler in-process.
export async function runListResetCoupons(plugin, providerId, ctx) {
  const fn = plugin && plugin.providers && plugin.providers[providerId] && plugin.providers[providerId].listResetCoupons;
  if (typeof fn !== "function") throw new Error("unknown provider listResetCoupons hook");
  return fn(ctx);
}

// runRedeemResetCoupon dispatches a provider's redeemResetCoupon handler in-process.
// Core Syncer owns FEFO selection, UUID requestId generation, and replay guards.
export async function runRedeemResetCoupon(plugin, providerId, ctx) {
  const fn = plugin && plugin.providers && plugin.providers[providerId] && plugin.providers[providerId].redeemResetCoupon;
  if (typeof fn !== "function") throw new Error("unknown provider redeemResetCoupon hook");
  return fn(ctx);
}
