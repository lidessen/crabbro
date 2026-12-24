import { expect, test } from "bun:test";
import { installOverviewSurface, surfaceRequested } from "../src/overview-surface";

test("surface requires both reference and surface query keys", () => {
  expect(surfaceRequested("?reference&surface")).toBe(true);
  expect(surfaceRequested("?surface=1&reference=1")).toBe(true);
  for (const search of ["", "?reference", "?surface", "?reference=surface", "?reference&surfaces"]) {
    expect(surfaceRequested(search)).toBe(false);
  }
});

function preview() {
  const host = Object.assign(new EventTarget(), { location: { hash: "#gateway" } });
  const attributes = new Set<string>();
  const root = {
    ownerDocument: { activeElement: null as HTMLElement | null },
    hasAttribute: (name: string) => attributes.has(name),
    toggleAttribute: (name: string, on: boolean) => on ? attributes.add(name) : attributes.delete(name),
    removeAttribute: (name: string) => attributes.delete(name),
  };
  const dispose = installOverviewSurface(root as unknown as HTMLElement, host as unknown as Window);
  return {
    dispose,
    document: root.ownerDocument,
    visible: () => attributes.has("data-overview-surface"),
    send: (type: string, props: Partial<KeyboardEvent> = {}) =>
      host.dispatchEvent(Object.assign(new Event(type), { key: "b", ...props })),
    navigate(hash: string) {
      host.location.hash = hash;
      host.dispatchEvent(new Event("hashchange"));
    },
  };
}

test("only Gateway Overview and its shorthand show the surface", () => {
  const page = preview();
  expect(page.visible()).toBe(true);
  for (const hash of ["#gateway/plans", "#gateway/routes", "#gateway/usage", "#gateway/overview/x", "#rules", ""]) {
    page.navigate(hash);
    expect(page.visible()).toBe(false);
  }
  page.navigate("#gateway/overview");
  expect(page.visible()).toBe(true);
  page.dispose();
  page.navigate("#gateway");
  expect(page.visible()).toBe(false);
});

test("holding B compares until release, blur or navigation", () => {
  const page = preview();
  page.send("keydown", { key: "B" });
  page.send("keyup", { key: "Shift" });
  expect(page.visible()).toBe(false);
  page.send("keyup", { ctrlKey: true });
  expect(page.visible()).toBe(true);
  page.send("keydown");
  expect(page.visible()).toBe(false);
  page.send("blur");
  expect(page.visible()).toBe(true);
  page.send("keydown");
  page.navigate("#gateway/routes");
  page.send("keyup");
  expect(page.visible()).toBe(false);
  page.navigate("#gateway");
  expect(page.visible()).toBe(true);
});

test("shortcuts, repeats and editing focus do not start comparison", () => {
  const page = preview();
  for (const props of [{ metaKey: true }, { ctrlKey: true }, { altKey: true }, { repeat: true }, { key: "v" }]) {
    page.send("keydown", props);
    expect(page.visible()).toBe(true);
  }
  for (const tag of ["input", "textarea", "select", "div"]) {
    page.document.activeElement = {
      isContentEditable: tag === "div",
      matches: (selector: string) => selector.split(", ").includes(tag),
    } as HTMLElement;
    page.send("keydown");
    expect(page.visible()).toBe(true);
  }
});
