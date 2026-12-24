import { parseView } from "./navigation";

export function surfaceRequested(search: string) {
  const params = new URLSearchParams(search);
  return params.has("reference") && params.has("surface");
}

export function installOverviewSurface(root: HTMLElement, host: Window) {
  let comparing = false;

  function render() {
    const route = parseView(host.location.hash);
    root.toggleAttribute("data-overview-surface",
      route.view === "gateway" && route.section === "overview" && !comparing);
  }

  function press(event: KeyboardEvent) {
    if (event.key.toLowerCase() !== "b" || event.repeat || event.metaKey || event.ctrlKey || event.altKey) return;
    if (!root.hasAttribute("data-overview-surface")) return;
    const target = root.ownerDocument.activeElement as HTMLElement | null;
    if (target?.isContentEditable || target?.matches("input, textarea, select")) return;
    comparing = true;
    render();
  }

  function restore() {
    comparing = false;
    render();
  }

  function release(event: KeyboardEvent) {
    if (comparing && (event.key.toLowerCase() === "b" || event.code === "KeyB")) restore();
  }

  host.addEventListener("hashchange", restore);
  host.addEventListener("keydown", press);
  host.addEventListener("keyup", release);
  host.addEventListener("blur", restore);
  render();
  return () => {
    host.removeEventListener("hashchange", restore);
    host.removeEventListener("keydown", press);
    host.removeEventListener("keyup", release);
    host.removeEventListener("blur", restore);
    root.removeAttribute("data-overview-surface");
  };
}
