import { Shell } from "../src/blocks/shell";
import { activeView } from "../src/navigation";
import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { createRuntime } from "meowjsx";
import { createWebRenderer } from "meowjsx/web";
import { Crab, Icon, Sprite, ViewIcon } from "../src/blocks/workbench-icons";
import { GatewayView } from "../src/blocks/gateway-view";

const renderer = createWebRenderer(createRuntime());
const read = (path: string) => readFileSync(new URL(path, import.meta.url));

test("the brand renders the original full-color native PNG inline", () => {
  const png = read("../../cmd/crabbro-ui/logo.png");
  expect(read("../../cmd/crabbro-web/logo.png")).toEqual(png);
  expect(renderer.renderToHtml(Crab())).toContain(`<img class="crab" src="data:image/png;base64,${png.toString("base64")}"`);
  for (const file of ["workbench.css", "styles.css"]) {
    expect(read("../src/" + file).toString()).toMatch(/\.crab\s*\{[^}]*border-radius:\s*28%/);
  }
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
  const html = renderer.renderToHtml(GatewayView({onSelect() {}, async onAction() {}, async onRefresh() {}}));
  for (const [id, icon] of Object.entries({overview: "server", plans: "sliders", routes: "route", usage: "chart"})) {
    expect(html.split(`href="#gateway/${id}"`)[1].split("</a>")[0]).toContain(`href="#pearl-ico-${icon}"`);
  }
});

test("other pages share the brand in the sidebar and page title", () => {
  const saved = activeView.value;
  try {
    activeView.value = "gateway";
    const html = renderer.renderToHtml(Shell());
    expect(html.split(renderer.renderToHtml(Crab())).length - 1).toBe(2);
  } finally {
    activeView.value = saved;
  }
});
