import { signal } from "meowjsx/signal";
import { gatewaySections, type GatewaySection } from "./gateway-contract";

export type View = "requests" | "gateway" | "offload" | "rules" | "daemon" | "settings";
export type SettingsSection = "credentials" | "plugins";

export const activeView = signal<View>("requests");
export const gatewaySection = signal<GatewaySection>("overview");
export const settingsSection = signal<SettingsSection>("credentials");

export function parseView(hash: string): { view: View; section?: GatewaySection; settingsSection?: SettingsSection } {
  const path = hash.replace(/^#/, "");
  if (path === "settings/plugins") return { view: "settings", settingsSection: "plugins" };
  if (path === "gateway/credentials" || path === "settings") return { view: "settings" };
  if (path === "rules" || path === "daemon" || path === "offload") return { view: path };
  if (path === "gateway") return { view: "gateway", section: "overview" };
  const section = gatewaySections.find(([id]) => path === `gateway/${id}`);
  if (section) return { view: "gateway", section: section[0] };
  return { view: "requests" };
}

export function syncView(hash: string) {
  const { view, section, settingsSection: nextSettingsSection } = parseView(hash);
  if (section) gatewaySection.value = section;
  if (view === "settings") settingsSection.value = nextSettingsSection ?? "credentials";
  activeView.value = view;
}

export function selectGatewaySection(section: GatewaySection) {
  window.location.hash = section === "credentials" ? "settings" : `gateway/${section}`;
}

export function selectSettingsSection(section: SettingsSection) {
  settingsSection.value = section;
  if (typeof window !== "undefined") {
    window.location.hash = section === "plugins" ? "settings/plugins" : "settings";
  }
}
