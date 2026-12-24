import { afterEach, expect, test } from "bun:test";
import { createRuntime } from "meowjsx";
import { createWebRenderer } from "meowjsx/web";
import {
  isCaptureBrowserSupported,
  openCaptureBrowser,
  type CaptureBrowserResult,
} from "../src/bridge";
import { openCaptureBrowser as previewOpenCaptureBrowser } from "../src/preview-bridge";
import {
  DEFAULT_CAPTURE_BROWSER_URL,
  Shell,
  captureBrowserBusySignal,
  captureBrowserErrorSignal,
  captureBrowserOpenSignal,
  captureBrowserUrlSignal,
  launchCaptureBrowser,
  toggleCaptureBrowserPanel,
} from "../src/blocks/shell";

const renderer = createWebRenderer(createRuntime());
const render = (node: Parameters<typeof renderer.renderToHtml>[0]) => renderer.renderToHtml(node);

const originalWindow = (globalThis as { window?: unknown }).window;

afterEach(() => {
  if (originalWindow === undefined) {
    delete (globalThis as { window?: unknown }).window;
  } else {
    (globalThis as { window?: unknown }).window = originalWindow;
  }
  captureBrowserOpenSignal.value = false;
  captureBrowserUrlSignal.value = DEFAULT_CAPTURE_BROWSER_URL;
  captureBrowserBusySignal.value = false;
  captureBrowserErrorSignal.value = null;
});

test("openCaptureBrowser degrades gracefully in non-desktop and preview environments", async () => {
  delete (globalThis as { window?: unknown }).window;
  expect(isCaptureBrowserSupported()).toBe(false);
  await expect(openCaptureBrowser("https://example.com")).rejects.toThrow(/desktop app/i);
  await expect(previewOpenCaptureBrowser("https://example.com")).rejects.toThrow(/desktop app/i);
});

test("openCaptureBrowser invokes Bridge.OpenCaptureBrowser on desktop runtime", async () => {
  const calls: Array<{ method: string; args: unknown[] }> = [];
  (globalThis as { window?: unknown }).window = {
    mygo: {
      async call<T>(method: string, ...args: unknown[]): Promise<T> {
        calls.push({ method, args });
        return { url: "https://example.com/path", proxyUrl: "http://127.0.0.1:23880" } as T;
      },
    },
  };
  expect(isCaptureBrowserSupported()).toBe(true);
  const res = await openCaptureBrowser("example.com/path");
  expect(res).toEqual({ url: "https://example.com/path", proxyUrl: "http://127.0.0.1:23880" });
  expect(calls).toEqual([{ method: "Bridge.OpenCaptureBrowser", args: ["example.com/path"] }]);
});

test("non-desktop shell disables Capture Browser button with clear tooltip and hides dialog", () => {
  captureBrowserOpenSignal.value = true;
  const html = render(Shell({ chrome: { desktop: false, hiddenMacTitlebar: false } }));
  expect(html).toContain('id="pearl-capture-browser-toggle"');
  expect(html).toContain("disabled");
  expect(html).toContain('title="Capture Browser requires the Crabbro desktop app"');
  expect(html).not.toContain('id="pearl-capture-browser-panel"');
});

test("desktop shell opens Capture Browser popover, shows inline errors, and closes on success", async () => {
  const chrome = { desktop: true, hiddenMacTitlebar: true };
  expect(render(Shell({ chrome }))).not.toContain('id="pearl-capture-browser-panel"');

  toggleCaptureBrowserPanel();
  const opened = render(Shell({ chrome }));
  expect(opened).toContain('id="pearl-capture-browser-panel"');
  expect(opened).toContain('id="pearl-capture-browser-url"');
  expect(opened).toContain(`placeholder="${DEFAULT_CAPTURE_BROWSER_URL}"`);
  expect(opened).toContain('id="pearl-capture-browser-open"');

  // Error path keeps popover open and renders inline alert.
  const failed = await launchCaptureBrowser("example.com", async () => {
    throw new Error("local proxy is not running");
  });
  expect(failed).toBe(false);
  expect(captureBrowserOpenSignal.value).toBe(true);
  expect(captureBrowserBusySignal.value).toBe(false);
  const withError = render(Shell({ chrome }));
  expect(withError).toContain('role="alert"');
  expect(withError).toContain("local proxy is not running");

  // Success path updates URL, clears error, and closes popover.
  let passedUrl: string | undefined;
  const succeeded = await launchCaptureBrowser("  example.com/test  ", async (url): Promise<CaptureBrowserResult> => {
    passedUrl = url;
    return { url: "https://example.com/test", proxyUrl: "http://127.0.0.1:23880" };
  });
  expect(succeeded).toBe(true);
  expect(passedUrl).toBe("example.com/test");
  expect(captureBrowserUrlSignal.value).toBe("https://example.com/test");
  expect(captureBrowserErrorSignal.value).toBeNull();
  expect(captureBrowserOpenSignal.value).toBe(false);
  expect(captureBrowserBusySignal.value).toBe(false);
  expect(render(Shell({ chrome }))).not.toContain('id="pearl-capture-browser-panel"');
});
