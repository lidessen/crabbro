import { installOverviewSurface, surfaceRequested } from "./overview-surface";
import { createRuntime } from "meowjsx";
import { createWebRenderer } from "meowjsx/web";
import { mapSignal } from "meowjsx/signal";
import { createMeowtail } from "meowtail";
import { defineMeowtailTheme,irisPreset,standardOptions } from "meowtail/theme";
import { createMeowtailTheme } from "meowtail/web";
import { App } from "./App";
import { theme } from "./data";
import { refreshSnapshot } from "./snapshot-store";
import { activeView, syncView } from "./navigation";
import { pollGateway } from "./gateway-store";
import { refreshSettings } from "./blocks/settings-view";
import "./styles.css";
import { handleSearchKeyDown, isReferenceMode, refreshRecording } from "./blocks/requests-view";

const root = document.querySelector<HTMLElement>("#app");
if (!root) throw new Error("Missing app root");

const runtime = createRuntime({
  plugins: [
    createMeowtail(),
    createMeowtailTheme({
      theme: defineMeowtailTheme({ preset: irisPreset }),
      config: mapSignal(theme, scheme => standardOptions.select({ scheme })),
    }),
  ],
});

function loadDestination() {
  syncView(window.location.hash);
  if (activeView.value === "gateway") pollGateway();
  if (activeView.value === "settings") void refreshSettings();
  void refreshRecording();
  if (activeView.value !== "requests" || !isReferenceMode()) void refreshSnapshot();
}

document.addEventListener("keydown", handleSearchKeyDown);
window.addEventListener("hashchange", loadDestination);
loadDestination();
createWebRenderer(runtime).render(<App />, root);
window.setInterval(() => {
  void refreshRecording();
  if (activeView.value === "gateway") pollGateway();
  if (activeView.value === "requests" && !isReferenceMode()) void refreshSnapshot();
}, 5_000);

if (import.meta.env.DEV && surfaceRequested(location.search)) {
  void import("./overview-surface.css");
  const dispose = installOverviewSurface(root, window);
  import.meta.hot?.dispose(dispose);
}
