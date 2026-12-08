import { signal } from "meowjsx/signal";
import { gatewaySections, type GatewaySection } from "./gateway-contract";

export type View = "requests" | "gateway" | "offload" | "rules" | "daemon" | "settings";

export const activeView = signal<View>("requests");
export const gatewaySection = signal<GatewaySection>("overview");

export function parseView(hash: string): { view: View; section?: GatewaySection } {
  const path = hash.replace(/^#/, "");
  if (path === "gateway/credentials" || path === "settings") return { view: "settings" };
  if (path === "rules" || path === "daemon" || path === "offload") return { view: path };
  if (path === "gateway") return { view: "gateway", section: "overview" };
  const section = gatewaySections.find(([id]) => path === `gateway/${id}`);
  if (section) return { view: "gateway", section: section[0] };
  return { view: "requests" };
}

export function syncView(hash: string) {
  const { view, section } = parseView(hash);
  if (section) gatewaySection.value = section;
  activeView.value = view;
}

export function selectGatewaySection(section: GatewaySection) {
  window.location.hash = section === "credentials" ? "settings" : `gateway/${section}`;
}
