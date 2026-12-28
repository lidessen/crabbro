// The Node --import loader was replaced by the Bun sandbox in preload.mjs,
// which installs a Bun.plugin onLoad/onResolve hook plus realm lockdown. This
// file stays as part of the embedded runtime so older extracted directories
// remain complete but is no longer imported by the worker or host.
export {};
