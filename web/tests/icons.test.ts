import { isAbsolute } from "node:path";
import { fileURLToPath } from "node:url";
import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { createRuntime } from "meowjsx";
import { createWebRenderer } from "meowjsx/web";
import { Crab, Icon, Sprite, ViewIcon } from "../src/blocks/workbench-icons";
import { GatewayView } from "../src/blocks/gateway-view";

const renderer = createWebRenderer(createRuntime());
const read = (path: string) => readFileSync(new URL(path, import.meta.url));

const pngPrefix = "data:image/png;base64,";
const logoPath = fileURLToPath(new URL("../../cmd/crabbro-web/logo.png", import.meta.url));
const original = readFileSync(logoPath);

function logoBytes(src: string) {
  if (src.startsWith(pngPrefix)) return Buffer.from(src.slice(pngPrefix.length), "base64");
  expect(isAbsolute(src)).toBe(true);
  return readFileSync(src);
}

test("both Bun inline asset representations preserve the original PNG bytes", () => {
  const png = readFileSync(logoPath);
  expect(png.subarray(0, 8)).toEqual(Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]));
  expect(logoBytes(logoPath)).toEqual(original);
  expect(logoBytes(pngPrefix + png.toString("base64"))).toEqual(original);
});

test("the rounded brand renders the full-color Crabbro PNG", () => {
  const html = renderer.renderToHtml(Crab());
  const src = html.match(/<img class="crab" src="([^"]+)"/)?.[1];
  if (!src) throw new Error("Missing brand image source");
  expect(logoBytes(src)).toEqual(original);
  expect(read("../src/workbench.css").toString()).toMatch(/\.crab\s*\{[^}]*border-radius:\s*28%/);
});

const lucideBodies: Record<string, string> = {
  list: `<line x1="8" x2="21" y1="6" y2="6"></line><line x1="8" x2="21" y1="12" y2="12"></line><line x1="8" x2="21" y1="18" y2="18"></line><line x1="3" x2="3.01" y1="6" y2="6"></line><line x1="3" x2="3.01" y1="12" y2="12"></line><line x1="3" x2="3.01" y1="18" y2="18"></line>`,
  route: `<circle cx="6" cy="18" r="2"></circle><path d="M9 18h7a4 4 0 0 0 0-8H8a3 3 0 0 1 0-6h7"></path><path d="m13 2 2 2-2 2"></path>`,
  terminal: `<path d="M4 17l6-6-6-6"></path><path d="M12 19h8"></path>`,
  chevron: `<path d="m6 9 6 6 6-6"></path>`,
  "chevron-right": `<path d="m9 18 6-6-6-6"></path>`,
  server: `<rect width="20" height="8" x="2" y="2" rx="2" ry="2"></rect><rect width="20" height="8" x="2" y="14" rx="2" ry="2"></rect><line x1="6" x2="6.01" y1="6" y2="6"></line><line x1="6" x2="6.01" y1="18" y2="18"></line>`,
  sliders: `<line x1="21" x2="14" y1="4" y2="4"></line><line x1="10" x2="3" y1="4" y2="4"></line><line x1="21" x2="12" y1="12" y2="12"></line><line x1="8" x2="3" y1="12" y2="12"></line><line x1="21" x2="16" y1="20" y2="20"></line><line x1="12" x2="3" y1="20" y2="20"></line><line x1="14" x2="14" y1="2" y2="6"></line><line x1="8" x2="8" y1="10" y2="14"></line><line x1="16" x2="16" y1="18" y2="22"></line>`,
  chart: `<path d="M3 3v18h18"></path><path d="M8 16v-3m4 3V8m4 8v-5m4 5V6"></path>`,
  lock: `<rect width="18" height="11" x="3" y="11" rx="2" ry="2"></rect><path d="M7 11V7a5 5 0 0 1 10 0v4"></path>`,
  replay: `<path d="M3 12a9 9 0 1 0 9-9 9.75 9.75 0 0 0-6.74 2.74L3 8"></path><path d="M3 3v5h5"></path>`,
  up: `<path d="m5 12 7-7 7 7"></path><path d="M12 19V5"></path>`,
  down: `<path d="M12 5v14"></path><path d="m19 12-7 7-7-7"></path>`,
  play: `<polygon points="6 3 20 12 6 21 6 3"></polygon>`,
  switch: `<rect width="20" height="12" x="2" y="6" rx="6"></rect><circle cx="16" cy="12" r="2"></circle>`,
  stop: `<rect width="16" height="16" x="4" y="4" rx="2"></rect>`,
  undo: `<path d="M3 7v6h6"></path><path d="M21 17a9 9 0 0 0-9-9 9 9 0 0 0-6 2.3L3 13"></path>`,
  save: `<path d="M15.2 3a2 2 0 0 1 1.4.6l3.8 3.8a2 2 0 0 1 .6 1.4V19a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2z"></path><path d="M17 21v-7a1 1 0 0 0-1-1H8a1 1 0 0 0-1 1v7"></path><path d="M7 3v4a1 1 0 0 0 1 1h7"></path>`,
  trash: `<path d="M3 6h18"></path><path d="M19 6v14c0 1-1 2-2 2H7c-1 0-2-1-2-2V6"></path><path d="M8 6V4c0-1 1-2 2-2h4c1 0 2 1 2 2v2"></path>`,
};

test("Lucide symbols match expected geometry and stroke", () => {
  const sprite = renderer.renderToHtml(Sprite());
  for (const [name, body] of Object.entries(lucideBodies)) {
    expect(sprite).toContain(`<symbol id="pearl-ico-${name}" viewBox="0 0 24 24" stroke-width="2">${body}</symbol>`);
  }
  expect(renderer.renderToHtml(Icon({name: "list"}))).toContain('fill="none" stroke="currentColor" stroke-linecap="round" stroke-linejoin="round"');
});

test("navigation links use the icons for their native functions", () => {
  const views = { requests: "list", gateway: "server", rules: "sliders", daemon: "server", offload: "route", settings: "lock" };
  for (const view of Object.keys(views) as (keyof typeof views)[]) {
    expect(renderer.renderToHtml(ViewIcon({view}))).toContain(`href="#pearl-ico-${views[view]}"`);
  }
  const html = renderer.renderToHtml(GatewayView({
    onSelect() {},
    async onAction() {},
    async onResetQuota(plan, scope, dryRun) { return { plan, scope, dryRun, redeemed: false, couponsAvailable: 0 }; },
    async onRefresh() {},
  }));
  for (const [id, icon] of Object.entries({overview: "server", plans: "sliders", routes: "route", usage: "chart"})) {
    expect(html.split(`href="#gateway/${id}"`)[1].split("</a>")[0]).toContain(`href="#pearl-ico-${icon}"`);
  }
});
