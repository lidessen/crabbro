import { readFileSync } from "node:fs";
import { afterEach, expect, test } from "bun:test";
import { createRuntime, type VNode } from "meowjsx";
import { createWebRenderer } from "meowjsx/web";
import { componentContent } from "./component-content";
import { activeView } from "../src/navigation";
import {
  clearSettingsTransientState,
  refreshSettings,
  setSettingsSearch,
  SettingsView,
} from "../src/blocks/settings-view";

const renderer = createWebRenderer(createRuntime());
const render = () => renderer.renderToHtml(SettingsView());
const record = { name: "provider/primary", updatedAt: "2026-01-02T10:30:00Z", sizeBytes: 24 };
const secondRecord = { name: "openai/direct", updatedAt: "2026-01-03T12:00:00Z", sizeBytes: 32 };
const originals = { window: globalThis.window, HTMLFormElement: globalThis.HTMLFormElement, FormData };

afterEach(() => {
  clearSettingsTransientState();
  setSettingsSearch("");
  activeView.value = "settings";
  for (const [key, value] of Object.entries(originals)) {
    if (value === undefined) Reflect.deleteProperty(globalThis, key);
    else Reflect.set(globalThis, key, value);
  }
});

function bridge(call: (method: string, ...args: unknown[]) => Promise<unknown>) {
  Object.assign(globalThis, { window: { mygo: { call } } });
}

function findNode(predicate: (vnode: VNode) => boolean): VNode {
  function visit(node: unknown): VNode | undefined {
    if (!node || typeof node !== "object") return;
    if (Array.isArray(node)) {
      for (const child of node) {
        const match = visit(child);
        if (match) return match;
      }
      return;
    }
    if ("value" in node) return visit(node.value);
    const vnode = node as VNode;
    if (predicate(vnode)) return vnode;
    const children = typeof vnode.type === "function" ? componentContent(vnode) : vnode.props?.children;
    return visit(children);
  }
  const result = visit(SettingsView());
  if (!result) throw new Error("Missing matching VNode");
  return result;
}

function find(tag: VNode["type"], label = "") {
  return findNode(vnode => {
    if (vnode.type !== tag) return false;
    if (!label) return true;
    const children = typeof vnode.type === "function" ? componentContent(vnode) : vnode.props?.children;
    return [children].flat().includes(label);
  }).props as Record<string, any>;
}

function findRow(name: string) {
  return findNode(vnode => vnode.type === "button" && vnode.props?.["data-credential"] === name).props as Record<string, any>;
}

function click(label: string) {
  const button = find("button", label);
  expect(!!button.disabled).toBe(false);
  return button.onClick();
}

function clickRow(name: string) {
  const button = findRow(name);
  expect(!!button.disabled).toBe(false);
  return button.onClick();
}

class TestForm extends FormData {
  reset() {
    this.delete("value");
    this.delete("name");
  }
}

function submit(name: string, value: string) {
  const form = new TestForm();
  form.set("name", name);
  form.set("value", value);
  Object.assign(globalThis, { HTMLFormElement: TestForm, FormData: class { constructor(target: TestForm) { return target; } } });
  const result = find("form").onSubmit({ currentTarget: form, preventDefault() {} });
  expect(form.has("value")).toBe(false);
  return result;
}

test("lists only credential metadata and preserves stale rows without allowing writes", async () => {
  bridge(async () => null);
  await refreshSettings();
  expect(render()).toContain("No credentials reported.");

  const longName = "a".repeat(256);
  bridge(async () => [record, { ...record, name: longName, updatedAt: "" }]);
  await click("Refresh");

  const css = readFileSync(new URL("../src/blocks/operations.css", import.meta.url), "utf8");
  expect(css).toContain("#cb-pearl .ops-settings-name {");
  expect(css).toContain("text-overflow: ellipsis;");
  expect(css).toContain("#cb-pearl .ops-settings-target {");
  expect(css).toContain("overflow-wrap: anywhere;");
  expect(css).toContain("@media (max-width: 560px)");

  const html = render();
  expect(html).toContain('<ul class="ops-settings-list" aria-label="Stored credentials"');
  expect(html).toContain("Secret values are never displayed.");
  expect(html).toContain('class="ops-settings-prefix">provider/</span>');
  expect(html).toContain('class="ops-settings-leaf">primary</span>');
  expect(html).toContain(new Date(record.updatedAt).toLocaleString());
  expect(html).toContain("Unavailable");
  expect(html).toContain('type="search"');
  expect(html).not.toContain('type="password"');
  expect(html).not.toContain("Confirm delete");
  expect(html).not.toContain("Delete…");

  bridge(async () => { throw new Error("offline"); });
  await click("Refresh");
  const staleHtml = render();
  expect(staleHtml).toContain("Refresh failed");
  expect(staleHtml).toContain(record.name);
  expect(find("button", "Add credential").disabled).toBe(true);
  expect(findRow(record.name).disabled).toBe(true);
  expect(find("button", "Refresh").disabled).toBe(false);
});

test("add and inline update clear passwords immediately and never echo bridge errors", async () => {
  const value = crypto.randomUUID();
  const names: unknown[] = [];
  let matched = false;
  bridge(async (method, name, input) => {
    if (method === "Bridge.ListSecrets") return [record];
    if (method !== "Bridge.SaveSecret") throw new Error("Unexpected call");
    names.push(name);
    matched = input === value;
    if (name === record.name) throw new Error(value);
  });
  await refreshSettings();

  click("Add credential");
  expect(render()).toContain('type="password"');
  expect(render()).toContain('autocomplete="new-password"');
  await submit(record.name, value);
  expect(names).toEqual([]);
  expect(render()).toContain("already exists");

  const saving = submit(" new ", value);
  expect(render()).not.toContain('type="password"');
  expect(findRow(record.name).disabled).toBe(true);
  await saving;
  expect(matched).toBe(true);
  expect(render()).toContain("Credential saved.");

  clickRow(record.name);
  const inlineHtml = render();
  expect(inlineHtml).toContain('aria-expanded="true"');
  expect(inlineHtml).toContain('type="password"');
  expect(inlineHtml).not.toContain('name="name"');

  await submit("different", value);
  expect(names).toEqual(["new", record.name]);
  const errHtml = render();
  expect(errHtml).toContain("Could not save credential.");
  expect(errHtml).not.toContain(value);
  expect(errHtml).not.toContain('type="password"');
});

test("inline delete requires confirmation and ignores repeat clicks until the list reloads", async () => {
  const deleted: unknown[] = [];
  bridge(async (method, name) => {
    if (method === "Bridge.ListSecrets") return deleted.length ? [] : [record];
    if (method === "Bridge.DeleteSecret") deleted.push(name);
  });
  await refreshSettings();

  clickRow(record.name);
  click("Delete…");
  expect(render()).toContain(`Delete “${record.name}”?`);
  const cancelled = find("button", "Confirm delete").onClick;
  click("Cancel");
  await cancelled();
  expect(deleted).toEqual([]);
  expect(render()).toContain('type="password"');

  click("Delete…");
  const confirm = find("button", "Confirm delete").onClick;
  const deleting = confirm();
  expect(find("button", "Refresh").disabled).toBe(true);
  await Promise.all([deleting, confirm()]);
  expect(deleted).toEqual([record.name]);
  expect(render()).toContain("Credential deleted.");
  expect(render()).not.toContain(record.name);
});

test("an older refresh cannot overwrite a newer credential list", async () => {
  const delayed = Promise.withResolvers<unknown>();
  let first = true;
  bridge(async () => {
    if (first) {
      first = false;
      return delayed.promise;
    }
    return [record];
  });
  const older = refreshSettings();
  await refreshSettings();
  delayed.resolve([]);
  await older;
  expect(render()).toContain(record.name);
});

test("searching while editing preserves the open inline editor and leaving settings clears transient state", async () => {
  bridge(async () => [record, secondRecord]);
  await refreshSettings();

  clickRow(record.name);
  expect(render()).toContain('aria-label="Update provider/primary"');

  // Filtering keeps the matching row visible and preserves the inline editor without closing it
  setSettingsSearch("provider");
  const filteredHtml = render();
  expect(filteredHtml).toContain('aria-label="Update provider/primary"');
  expect(filteredHtml).toContain("1 of 2");
  expect(filteredHtml).toContain('<li class="ops-settings-item" hidden>');

  // Non-matching search shows Clear filter without losing editor state
  setSettingsSearch("does-not-exist");
  const noMatchHtml = render();
  expect(noMatchHtml).toContain("No credentials match");
  expect(noMatchHtml).toContain("Clear filter");
  expect(noMatchHtml).toContain('<ul class="ops-settings-list" aria-label="Stored credentials" hidden>');

  // Clearing search restores the open inline editor
  click("Clear filter");
  expect(render()).toContain('aria-label="Update provider/primary"');
  expect(render()).not.toContain("No credentials match");

  // Leaving Settings clears editor and search query
  setSettingsSearch("openai");
  activeView.value = "gateway";
  await Promise.resolve();
  const afterLeave = render();
  expect(afterLeave).not.toContain('type="password"');
  expect(afterLeave).not.toContain("1 of 2");
  expect(afterLeave).toContain('class="ops-settings-count">2</span>');
});
