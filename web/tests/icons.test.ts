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
const original = read("../../cmd/crabbro-ui/logo.png");

function logoBytes(src: string) {
  if (src.startsWith(pngPrefix)) return Buffer.from(src.slice(pngPrefix.length), "base64");
  expect(isAbsolute(src)).toBe(true);
  return readFileSync(src);
}

test("both Bun inline asset representations preserve the original PNG bytes", () => {
  const png = readFileSync(logoPath);
  expect(logoBytes(logoPath)).toEqual(original);
  expect(logoBytes(pngPrefix + png.toString("base64"))).toEqual(original);
});

test("the rounded brand renders the original full-color native PNG", () => {
  const html = renderer.renderToHtml(Crab());
  const src = html.match(/<img class="crab" src="([^"]+)"/)?.[1];
  if (!src) throw new Error("Missing brand image source");
  expect(logoBytes(src)).toEqual(original);
  expect(read("../src/workbench.css").toString()).toMatch(/\.crab\s*\{[^}]*border-radius:\s*28%/);
});

test("Lucide symbols match native geometry and stroke", () => {
  const native = read("../../cmd/crabbro-ui/icons.go").toString();
  const sprite = renderer.renderToHtml(Sprite());
  const aliases: Record<string, string> = { Shell: "terminal", ChevronDown: "chevron", ChevronRight: "chevron-right" };
  for (const key of ["List", "Route", "Shell", "ChevronDown", "ChevronRight", "Server", "Sliders",
    "Chart", "Lock", "Replay", "Up", "Down", "Play", "Switch", "Stop", "Undo", "Save", "Trash"]) {
    const name = aliases[key] ?? key.toLowerCase();
    const source = native.split("\n").find(line => line.trim().split(/\s+/)[0] === "icon" + key)!;
    const body = source.split("`")[1].replace(/<(\w+)([^>]*)\/>/g, "<$1$2></$1>");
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
