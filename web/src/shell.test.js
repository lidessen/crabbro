import { afterEach, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { createRuntime } from "meowjsx";
import { createWebRenderer } from "meowjsx/web";
import { App } from "./App";
import { activeView, searchQuery } from "./data";
import { handleSearchKeyDown, searchOpenSignal } from "./blocks/requests-view";
import { Crab, Sprite, ViewIcon } from "./blocks/workbench-icons";

const renderer = createWebRenderer(createRuntime());
const render = node => renderer.renderToHtml(node);
const views = ["Requests", "Gateway", "Offload", "Rules", "Daemon", "Settings"];
const original = activeView.value;

afterEach(() => {
  activeView.value = original;
  searchOpenSignal.value = false;
  searchQuery.value = "";
});

test("every destination shares one header, native sprite and rounded full-color logo", () => {
  const png = readFileSync(new URL("../../cmd/crabbro-ui/logo.png", import.meta.url));
  expect(render(Crab())).toContain(png.toString("base64"));
  expect(readFileSync(new URL("./workbench.css", import.meta.url), "utf8")).toMatch(/\.crab\s*\{[^}]*border-radius:\s*28%/);
  for (const name of views) {
    activeView.value = name.toLowerCase();
    const html = render(App());
    for (const marker of ['id="cb-pearl"', '<header class="bar"', render(Crab()), render(Sprite()),
      'id="pearl-record-toggle"', 'id="cb-font"', 'aria-label="Appearance"']) {
      expect(html.split(marker)).toHaveLength(2);
    }
    expect(html.includes('<main class="workspace-page">')).toBe(name !== "Requests");
    expect(html).not.toContain("brand-trigger");
    const nav = html.split('class="workspace-nav"')[1].split("</nav>")[0];
    expect(nav.split('aria-current="page"')).toHaveLength(2);
    for (const label of views) {
      const view = label.toLowerCase();
      const current = label === name ? ' aria-current="page"' : "";
      expect(nav).toContain(`<a href="#${view}"${current}>${render(ViewIcon({view}))}${label}</a>`);
    }
  }
});

test("only Requests handles search shortcuts and exposes a list search button", () => {
  const press = key => {
    let handled = false;
    handleSearchKeyDown({ key, metaKey: key === "f", preventDefault() { handled = true; } });
    return handled;
  };
  activeView.value = "requests";
  const list = render(App()).split('class="traffic-pane"')[1];
  expect(list).toContain('class="search-trigger" aria-label="Search requests"');
  expect(list).not.toContain('id="pearl-search-input"');
  expect(press("f")).toBe(true);
  expect(render(App())).toContain('id="pearl-search-input"');
  searchQuery.value = "cart";
  for (const label of views.slice(1)) {
    activeView.value = label.toLowerCase();
    for (const key of ["f", "/", "Escape"]) expect(press(key)).toBe(false);
    expect(searchQuery.value).toBe("cart");
  }
  activeView.value = "requests";
  expect(press("Escape")).toBe(true);
  expect(searchQuery.value).toBe("");
  expect(searchOpenSignal.value).toBe(true);
  expect(press("Escape")).toBe(true);
  expect(searchOpenSignal.value).toBe(false);
});
