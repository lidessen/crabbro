import { mapSignal, signal } from "meowjsx/signal";
import { openCaptureBrowser, type CaptureBrowserResult } from "../bridge";
import { theme } from "../data";
import { Crab, Icon, SelectChevron, Sprite, ViewIcon } from "./workbench-icons";
import {
  RequestsView, effectiveRecording, recordingBusy, recordingErrorSignal, toggleRecording,
} from "./requests-view";
import { refreshGateway, runGatewayAction, runResetQuota } from "../gateway-store";
import { activeView, selectGatewaySection, type View } from "../navigation";
import "../workbench.css";
import { GatewayView } from "./gateway-view";
import { RulesView } from "./rules-view";
import { DaemonView } from "./daemon-view";
import { OffloadView } from "./offload-view";
import { SettingsView } from "./settings-view";

export interface HostChrome {
  desktop: boolean;
  hiddenMacTitlebar: boolean;
}

const NAV_VIEWS: readonly (readonly [View, string])[] = [
  ["requests", "Requests"],
  ["gateway", "Gateway"],
  ["offload", "Offload"],
  ["rules", "Rules"],
  ["daemon", "Daemon"],
  ["settings", "Settings"],
];

const ariaBool = (value: boolean): "true" | "false" => (value ? "true" : "false");

export function detectHostChrome(
  env: { mygo?: unknown; platform?: string; userAgent?: string } = typeof window !== "undefined"
    ? {
        mygo: window.mygo,
        platform: typeof navigator !== "undefined" ? navigator.platform : "",
        userAgent: typeof navigator !== "undefined" ? navigator.userAgent : "",
      }
    : {},
): HostChrome {
  const desktop = Boolean(env.mygo);
  const isMac = /mac/i.test(env.platform ?? "") || /macintosh|mac os x/i.test(env.userAgent ?? "");
  return { desktop, hiddenMacTitlebar: desktop && isMac };
}

const face = signal("System");
const fonts = signal<string[]>([]);
let themeOverridden = false;

function applyTheme(value: "light" | "dark", manual: boolean) {
  if (manual) themeOverridden = true;
  theme.value = value;
  if (typeof document !== "undefined") {
    document.documentElement.style.colorScheme = value;
  }
}

if (typeof window !== "undefined" && typeof document !== "undefined") {
  if (typeof window.matchMedia === "function") {
    const colorSchemeQuery = window.matchMedia("(prefers-color-scheme: dark)");
    applyTheme(colorSchemeQuery.matches ? "dark" : "light", false);
    colorSchemeQuery.addEventListener?.("change", event => {
      if (!themeOverridden) {
        applyTheme(event.matches ? "dark" : "light", false);
      }
    });
  }
  if (document.fonts && typeof document.fonts.load === "function") {
    for (const name of ["Inter", "Geist"]) {
      void document.fonts
        .load(`500 13px ${name}`, "Gateway")
        .then(result => {
          if (result.length && !fonts.value.includes(name)) {
            fonts.value = [...fonts.value, name];
          }
        })
        .catch(() => {});
    }
  }
}

export const DEFAULT_CAPTURE_BROWSER_URL = "https://example.com";
export const captureBrowserOpenSignal = signal(false);
export const captureBrowserUrlSignal = signal(DEFAULT_CAPTURE_BROWSER_URL);
export const captureBrowserBusySignal = signal(false);
export const captureBrowserErrorSignal = signal<string | null>(null);

export function toggleCaptureBrowserPanel() {
  const next = !captureBrowserOpenSignal.value;
  captureBrowserOpenSignal.value = next;
  if (next) captureBrowserErrorSignal.value = null;
}

export async function launchCaptureBrowser(
  url?: string,
  opener: (url?: string) => Promise<CaptureBrowserResult> = openCaptureBrowser,
): Promise<boolean> {
  if (captureBrowserBusySignal.value) return false;
  captureBrowserBusySignal.value = true;
  captureBrowserErrorSignal.value = null;
  try {
    const requested = (url ?? captureBrowserUrlSignal.value).trim();
    const result = await opener(requested);
    captureBrowserUrlSignal.value = result.url || requested || DEFAULT_CAPTURE_BROWSER_URL;
    captureBrowserOpenSignal.value = false;
    return true;
  } catch (error) {
    captureBrowserErrorSignal.value = error instanceof Error && error.message
      ? error.message
      : "Could not open Capture Browser";
    return false;
  } finally {
    captureBrowserBusySignal.value = false;
  }
}

function CaptureBrowserControl({ chrome }: { chrome: HostChrome }) {
  return (
    <div class="capture-browser">
      {mapSignal(captureBrowserOpenSignal, isOpen => (
        <>
          <button
            type="button"
            class="capture-browser-btn"
            id="pearl-capture-browser-toggle"
            aria-expanded={ariaBool(isOpen)}
            aria-controls={isOpen && chrome.desktop ? "pearl-capture-browser-panel" : undefined}
            aria-haspopup="dialog"
            disabled={!chrome.desktop}
            title={chrome.desktop ? "Open isolated Capture Browser" : "Capture Browser requires the Crabbro desktop app"}
            onClick={() => toggleCaptureBrowserPanel()}
          >
            <Icon name="globe" />
            <span class="capture-browser-label">Browser</span>
          </button>
          {isOpen && chrome.desktop ? (
            <form
              class="capture-browser-panel"
              id="pearl-capture-browser-panel"
              role="dialog"
              aria-label="Open Capture Browser"
              onSubmit={(e: Event) => {
                e.preventDefault();
                void launchCaptureBrowser();
              }}
            >
              {mapSignal(captureBrowserBusySignal, isBusy => (
                <>
                  <label class="capture-browser-field" for="pearl-capture-browser-url">
                    <span>Initial URL</span>
                    <input
                      id="pearl-capture-browser-url"
                      type="text"
                      inputMode="url"
                      autocomplete="off"
                      spellcheck={false}
                      placeholder={DEFAULT_CAPTURE_BROWSER_URL}
                      value={captureBrowserUrlSignal}
                      disabled={isBusy}
                      onInput={(e: Event) => {
                        captureBrowserUrlSignal.value = (e.target as HTMLInputElement).value;
                      }}
                      onKeyDown={(e: KeyboardEvent) => {
                        if (e.key === "Escape") {
                          e.preventDefault();
                          captureBrowserOpenSignal.value = false;
                          captureBrowserErrorSignal.value = null;
                        }
                      }}
                    />
                  </label>
                  <div class="capture-browser-actions">
                    <button
                      type="button"
                      class="capture-browser-cancel"
                      disabled={isBusy}
                      onClick={() => {
                        captureBrowserOpenSignal.value = false;
                        captureBrowserErrorSignal.value = null;
                      }}
                    >
                      Cancel
                    </button>
                    <button
                      type="submit"
                      class="capture-browser-submit"
                      id="pearl-capture-browser-open"
                      disabled={isBusy}
                    >
                      {isBusy ? "Opening…" : "Open"}
                    </button>
                  </div>
                </>
              ))}
              {mapSignal(captureBrowserErrorSignal, err =>
                err ? (
                  <div class="capture-browser-error" role="alert">
                    {err}
                  </div>
                ) : null,
              )}
            </form>
          ) : null}
        </>
      ))}
    </div>
  );
}

function Header({ chrome }: { chrome: HostChrome }) {
  return (
    <header class="bar">
      <div class="brand">
        <Crab />
        <span class="brand-name">Crabbro</span>
      </div>
      <nav class="workspace-nav" aria-label="Workbench">
        {NAV_VIEWS.map(([id, label]) => (
          <a href={`#${id}`} aria-current={mapSignal(activeView, view => view === id ? "page" : undefined)}>
            <ViewIcon view={id} />{label}
          </a>
        ))}
      </nav>

      <div class="capture">
        <div class="capture-copy">
          {mapSignal(effectiveRecording, r => (
            <div class="capture-label" id="pearl-record-label">
              {r ? (r.recording ? "Recording" : "Paused") : "Recording unknown"}
            </div>
          ))}
        </div>
        {mapSignal(recordingBusy, isBusy =>
          mapSignal(effectiveRecording, r => (
            <button
              type="button"
              class="record-control"
              id="pearl-record-toggle"
              role="switch"
              aria-labelledby="pearl-record-label"
              aria-checked={ariaBool(Boolean(r?.recording))}
              disabled={isBusy || !r}
              onClick={() => void toggleRecording()}
            >
              <span class="switch-track" aria-hidden="true">
                <span class="switch-thumb" />
              </span>
            </button>
          )),
        )}
        {mapSignal(recordingErrorSignal, err =>
          err ? (
            <span class="capture-err" role="status" title={err} aria-label={err}>
              ⚠
            </span>
          ) : null,
        )}
        <CaptureBrowserControl chrome={chrome} />
      </div>

      <div class="test-type">
        <div class="typebox">
          {mapSignal(fonts, available => (
            <select
              id="cb-font"
              aria-label="Interface font"
              value={face}
              onChange={(e: Event) => {
                face.value = (e.target as HTMLSelectElement).value;
              }}
            >
              {["System", "Inter", "Geist"].map(f => (
                <option value={f} disabled={f !== "System" && !available.includes(f)} selected={face.value === f}>
                  {f}
                </option>
              ))}
            </select>
          ))}
          <SelectChevron />
        </div>
        <div class="modes" role="group" aria-label="Appearance">
          {mapSignal(theme, currentTheme => (
            <>
              <button
                type="button"
                data-mode="day"
                aria-label="Light"
                aria-pressed={ariaBool(currentTheme === "light")}
                title="Light"
                onClick={() => applyTheme("light", true)}
              >
                <svg class="ico" viewBox="0 0 24 24" aria-hidden="true">
                  <circle cx="12" cy="12" r="4" />
                  <path d="M12 2v2m0 16v2M2 12h2m16 0h2M5 5l1.5 1.5M17.5 17.5 19 19M5 19l1.5-1.5m11-11L19 5" />
                </svg>
              </button>
              <button
                type="button"
                data-mode="night"
                aria-label="Dark"
                aria-pressed={ariaBool(currentTheme === "dark")}
                title="Dark"
                onClick={() => applyTheme("dark", true)}
              >
                <svg class="ico" viewBox="0 0 24 24" aria-hidden="true">
                  <path d="M20.8 14A9 9 0 0 1 10 3.2a9 9 0 1 0 10.8 10.8Z" />
                </svg>
              </button>
            </>
          ))}
        </div>
      </div>
    </header>
  );
}

function destination(view: Exclude<View, "requests">) {
  switch (view) {
    case "gateway": return <GatewayView onSelect={selectGatewaySection} onAction={runGatewayAction} onResetQuota={runResetQuota} onRefresh={refreshGateway}/>;
    case "offload": return <OffloadView/>;
    case "rules": return <RulesView/>;
    case "daemon": return <DaemonView/>;
    case "settings": return <SettingsView/>;
  }
}

export function Shell({ chrome = detectHostChrome() }: { chrome?: HostChrome } = {}) {
  return (
    <div
      id="cb-pearl"
      aria-label="Crabbro"
      data-host={chrome.desktop ? "desktop" : undefined}
      data-titlebar={chrome.hiddenMacTitlebar ? "hidden-macos" : undefined}
      data-recording={mapSignal(effectiveRecording, r => (r?.recording ? "on" : "off"))}
      data-appearance={mapSignal(theme, t => (t === "dark" ? "night" : "day"))}
      data-face={face}
    >
      <Sprite />
      <Header chrome={chrome} />
      {mapSignal(activeView, view => view === "requests"
        ? <RequestsView />
        : <main class="workspace-page">{destination(view)}</main>
      )}
    </div>
  );
}
