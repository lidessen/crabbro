import { afterEach, expect, test } from "bun:test";
import { createRuntime } from "meowjsx";
import { createWebRenderer } from "meowjsx/web";
import { App } from "../src/App";
import { activeView, type View } from "../src/navigation";
import { searchQuery } from "../src/data";
import { handleSearchKeyDown, searchOpenSignal } from "../src/blocks/requests-view";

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

test("every destination shares one navigation with all six links and marks only the current view", () => {
  for (const [currentView] of views) {
    activeView.value = currentView;
    const html = render(App());
    const nav = html.split('aria-label="Workbench"')[1].split("</nav>")[0];
    expect(nav.match(/<a /g)).toHaveLength(6);
    expect(nav.split('aria-current="page"')).toHaveLength(2);
    for (const [view] of views) {
      const current = view === currentView ? ' aria-current="page"' : "";
      expect(nav).toContain(`href="#${view}"${current}`);
    }
  }
});

test("only Requests handles search shortcuts and exposes list search", () => {
  const press = (key: string) => {
    let handled = false;
    handleSearchKeyDown({ key, metaKey: key === "f", preventDefault() { handled = true; } } as KeyboardEvent);
    return handled;
  };
  activeView.value = "requests";
  expect(press("f")).toBe(true);
  expect(render(App())).toContain('id="pearl-search-input"');
  searchQuery.value = "cart";
  for (const [view] of views.slice(1)) {
    activeView.value = view;
    for (const key of ["f", "/", "Escape"]) expect(press(key), `${view}:${key}`).toBe(false);
    expect(searchQuery.value).toBe("cart");
  }
  activeView.value = "requests";
  expect(press("Escape")).toBe(true);
  expect(searchQuery.value).toBe("");
  expect(searchOpenSignal.value).toBe(true);
  expect(press("Escape")).toBe(true);
  expect(searchOpenSignal.value).toBe(false);
});
