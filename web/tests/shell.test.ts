import { afterEach, expect, test } from "bun:test";
import { createRuntime } from "meowjsx";
import { createWebRenderer } from "meowjsx/web";
import { App } from "../src/App";
import { activeView, type View } from "../src/navigation";
import { searchQuery } from "../src/data";
import { handleSearchKeyDown, searchOpenSignal } from "../src/blocks/requests-view";
import { Crab, Sprite, ViewIcon } from "../src/blocks/workbench-icons";

const renderer = createWebRenderer(createRuntime());
const render = (node: Parameters<typeof renderer.renderToHtml>[0]) => renderer.renderToHtml(node);
const views = [
  ["requests", "Requests"], ["gateway", "Gateway"], ["offload", "Offload"],
  ["rules", "Rules"], ["daemon", "Daemon"], ["settings", "Settings"],
] as const satisfies readonly [View, string][];
const original = activeView.value;

afterEach(() => {
  activeView.value = original;
  searchOpenSignal.value = false;
  searchQuery.value = "";
});

test("every destination shares one header, sprite, logo and all six navigation links", () => {
  for (const [currentView] of views) {
    activeView.value = currentView;
    const html = render(App());
    for (const marker of ['id="cb-pearl"', '<header class="bar"', render(Crab()), render(Sprite()),
      'id="pearl-record-toggle"', 'id="cb-font"', 'aria-label="Appearance"']) {
      expect(html.split(marker)).toHaveLength(2);
    }
    expect(html.includes('<main class="workspace-page">')).toBe(currentView !== "requests");
    expect(html).not.toContain("brand-trigger");
    expect(html).not.toContain("workbench-nav-menu");
    const header = html.split('<header class="bar">')[1].split("</header>")[0];
    expect(header).toContain(render(Crab()));
    expect(header).toContain('id="pearl-record-toggle" role="switch"');
    expect(header).toContain('id="cb-font" aria-label="Interface font"');
    for (const font of ["System", "Inter", "Geist"]) expect(header).toContain(`<option value="${font}"`);
    for (const mode of ["Light", "Dark"]) expect(header).toContain(`aria-label="${mode}" aria-pressed=`);
    const nav = header.split('class="workspace-nav" aria-label="Workbench"')[1].split("</nav>")[0];
    expect(nav.match(/<a /g)).toHaveLength(6);
    expect(nav.split('aria-current="page"')).toHaveLength(2);
    for (const [view, label] of views) {
      const current = view === currentView ? ' aria-current="page"' : "";
      expect(nav).toContain(`<a href="#${view}"${current}>${render(ViewIcon({view}))}${label}</a>`);
    }
  }
});

test("only Requests handles search shortcuts and exposes a list search button", () => {
  const press = (key: string) => {
    let handled = false;
    handleSearchKeyDown({ key, metaKey: key === "f", preventDefault() { handled = true; } } as KeyboardEvent);
    return handled;
  };
  activeView.value = "requests";
  const list = render(App()).split('class="traffic-pane"')[1];
  expect(list).toContain('class="search-trigger" aria-label="Search requests"');
  expect(list).not.toContain('id="pearl-search-input"');
  expect(press("f")).toBe(true);
  expect(render(App())).toContain('id="pearl-search-input"');
  searchQuery.value = "cart";
  for (const [view] of views.slice(1)) {
    activeView.value = view;
    expect(render(App())).not.toContain('class="search-trigger"');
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
