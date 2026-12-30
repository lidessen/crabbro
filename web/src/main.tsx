import { createRuntime } from "meowjsx";
import { createWebRenderer } from "meowjsx/web";
import { derived } from "meowjsx/signal";
import { css } from "meowcss/meowjsx";
import { createMeowtail } from "meowtail";
import {
  assembleMeowtailTheme,
  irisPreset,
  standardOptions,
  tableStyleGroup,
  uiTokens,
} from "meowtail/theme";
import { createMeowtailTheme } from "meowtail/web";
import { App } from "./App";
import { theme } from "./data";
import { refreshSnapshot } from "./snapshot-store";
import { activeView, settingsSection, syncView } from "./navigation";
import { pollGateway } from "./gateway-store";
import { refreshSettings } from "./blocks/settings-view";
import { refreshPlugins } from "./blocks/plugins-view";
import "./styles.css";
import "./overview-surface.css";
import { handleSearchKeyDown, isReferenceMode, refreshRecording } from "./blocks/requests-view";
import { installSelectionMotion } from "./selection-motion";

const root = document.querySelector<HTMLElement>("#app");
if (!root) throw new Error("Missing app root");

/** Minimal Callout CSS matching Meowtail's token surface so Crabbro ships only Callout + Table styles. */
const calloutStyles = css`
  [data-slot="callout"] {
    --callout-accent: ${uiTokens.accent.base};
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    align-items: start;
    gap: ${uiTokens.space.group};
    min-inline-size: 0;
    padding: ${uiTokens.space.insetBlock} ${uiTokens.space.insetInline};
    border-radius: ${uiTokens.radius.md};
    background: ${uiTokens.status.infoSoft};
    color: ${uiTokens.ink.secondary};
    overflow-wrap: anywhere;
  }
  [data-slot="callout-title"] {
    margin: 0;
    font-weight: 600;
    color: ${uiTokens.ink.primary};
  }
  [data-slot="callout-body"] {
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    gap: ${uiTokens.space.group};
  }
`;

const runtime = createRuntime({
  plugins: [
    createMeowtail(),
    createMeowtailTheme({
      theme: assembleMeowtailTheme({
        preset: irisPreset,
        groups: [tableStyleGroup],
        styles: [calloutStyles],
      }),
      tailwind: false,
      config: derived(() => standardOptions.select({ scheme: theme.value })),
    }),
  ],
});

function loadDestination() {
  syncView(window.location.hash);
  if (activeView.value === "gateway") pollGateway();
  if (activeView.value === "settings") {
    if (settingsSection.value === "plugins") void refreshPlugins();
    else void refreshSettings();
  }
  void refreshRecording();
  if (activeView.value !== "requests" || !isReferenceMode()) void refreshSnapshot();
}

function pollActiveView() {
  if (document.hidden) return;
  void refreshRecording();
  if (activeView.value === "gateway") pollGateway();
  if (activeView.value === "requests" && !isReferenceMode()) void refreshSnapshot();
}

function onVisibilityChange() {
  if (!document.hidden) pollActiveView();
}

document.addEventListener("keydown", handleSearchKeyDown);
window.addEventListener("hashchange", loadDestination);
document.addEventListener("visibilitychange", onVisibilityChange);
loadDestination();
createWebRenderer(runtime).render(<App />, root);
const stopSelectionMotion = installSelectionMotion({ root });
const pollTimer = window.setInterval(pollActiveView, 5_000);
if (import.meta.hot) {
  import.meta.hot.dispose(stopSelectionMotion);
  import.meta.hot.dispose(() => {
    window.clearInterval(pollTimer);
    document.removeEventListener("keydown", handleSearchKeyDown);
    window.removeEventListener("hashchange", loadDestination);
    document.removeEventListener("visibilitychange", onVisibilityChange);
  });
}
