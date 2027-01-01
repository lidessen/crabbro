import { isAbsolute } from "node:path";
import { fileURLToPath } from "node:url";
import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { createRuntime } from "meowjsx";
import { createWebRenderer } from "meowjsx/web";
import { Crab, Icon, Sprite, ViewIcon } from "../src/blocks/workbench-icons";

const renderer = createWebRenderer(createRuntime());
const pngPrefix = "data:image/png;base64,";
const logoPath = fileURLToPath(new URL("../../cmd/crabbro-web/logo.png", import.meta.url));
const original = readFileSync(logoPath);

function logoBytes(src: string) {
  if (src.startsWith(pngPrefix)) return Buffer.from(src.slice(pngPrefix.length), "base64");
  expect(isAbsolute(src)).toBe(true);
  return readFileSync(src);
}

test("the brand renders the full-color Crabbro PNG", () => {
  const html = renderer.renderToHtml(Crab());
  const src = html.match(/<img class="crab" src="([^"]+)"/)?.[1];
  if (!src) throw new Error("Missing brand image source");
  expect(logoBytes(src)).toEqual(original);
});

test("sprite defines every icon referenced by navigation and views", () => {
  const sprite = renderer.renderToHtml(Sprite());
  const viewIcons = { requests: "list", gateway: "server", rules: "sliders", daemon: "server", offload: "route", settings: "lock" };
  for (const [view, icon] of Object.entries(viewIcons) as [keyof typeof viewIcons, string][]) {
    expect(renderer.renderToHtml(ViewIcon({ view }))).toContain(`href="#pearl-ico-${icon}"`);
    expect(sprite).toContain(`id="pearl-ico-${icon}"`);
  }
  expect(renderer.renderToHtml(Icon({ name: "list" }))).toContain('fill="none" stroke="currentColor"');
  expect(sprite).toContain('viewBox="0 0 24 24"');
});
