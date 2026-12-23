import { createRuntime } from "meowjsx";
import { createWebRenderer } from "meowjsx/web";
import { mapSignal } from "meowjsx/signal";
import { createMeowtail } from "meowtail";
import { defineMeowtailTheme,irisPreset,standardOptions } from "meowtail/theme";
import { createMeowtailTheme } from "meowtail/web";
import { App } from "./App";
import { snapshot,theme } from "./data";
import { loadSnapshot } from "./bridge";
import { activeView, syncView } from "./navigation";
import { pollGateway } from "./gateway-store";
import { refreshSettings } from "./blocks/settings-view";
import "./styles.css";
import { isReferenceMode, refreshRecording } from "./blocks/requests-view";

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

let snapshotRevision = 0;
async function refreshSnapshot() {
  if (isReferenceMode()) return;
  const rev = ++snapshotRevision;
  const data = await loadSnapshot();
  if (rev === snapshotRevision && !isReferenceMode()) {
    snapshot.value = data;
  }
}

function loadDestination() {
  syncView(window.location.hash);
  if (activeView.value === "gateway") pollGateway();
  if (activeView.value === "settings") void refreshSettings();
  if (activeView.value === "offload") void refreshSnapshot();
  if (activeView.value === "requests" && !isReferenceMode()) {
    void refreshSnapshot();
    void refreshRecording();
  }
}

window.addEventListener("hashchange", loadDestination);
loadDestination();
createWebRenderer(runtime).render(<App />, root);
if (!isReferenceMode() && activeView.value !== "offload" && activeView.value !== "requests") {
  void refreshSnapshot();
}
window.setInterval(() => {
  if (activeView.value === "gateway") pollGateway();
  if (activeView.value === "requests" && !isReferenceMode()) {
    void refreshSnapshot();
    void refreshRecording();
  }
}, 5_000);
