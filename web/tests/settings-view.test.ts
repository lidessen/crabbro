import { readFileSync } from "node:fs";
import { Table, type TableProps } from "meowtail/components";
import { componentContent } from "./component-content";
import { afterEach, expect, test } from "bun:test";
import { createRuntime, type VNode } from "meowjsx";
import { createWebRenderer } from "meowjsx/web";
import { refreshSettings, SettingsView } from "../src/blocks/settings-view";

const renderer = createWebRenderer(createRuntime());
const render = () => renderer.renderToHtml(SettingsView());
const record = { name: "provider/primary", updatedAt: "2026-01-02T10:30:00Z", sizeBytes: 24 };
const originals = { window: globalThis.window, HTMLFormElement: globalThis.HTMLFormElement, FormData };

afterEach(() => {
  for (const [key, value] of Object.entries(originals)) {
    if (value === undefined) Reflect.deleteProperty(globalThis, key);
    else Reflect.set(globalThis, key, value);
  }
});

function bridge(call: (method: string, ...args: unknown[]) => Promise<unknown>) {
  Object.assign(globalThis, { window: { mygo: { call } } });
}

function find(tag: VNode["type"], label = "") {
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
    const children = typeof vnode.type === "function" ? componentContent(vnode) : vnode.props?.children;
    if (vnode.type === tag && (!label || [children].flat().includes(label))) return vnode;
    return visit(children);
  }
  const result = visit(SettingsView());
  if (!result) throw new Error(`Missing ${tag} ${label}`);
  return result.props as Record<string, any>;
}

function click(label: string) {
  const button = find("button", label);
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
  bridge(async () => [record, { ...record, name: "a".repeat(256), updatedAt: "" }]);
  await click("Refresh");
  const table = find(Table) as TableProps;
  expect(table.narrow).toBe("stack");
  expect(table.columns.every(column => column.resizable === false)).toBe(true);
  expect(table.columns.find(column => column.id === "name")?.width).toBeGreaterThanOrEqual(280);
  const css = readFileSync(new URL("../src/blocks/operations.css", import.meta.url), "utf8");
  expect(css).toContain("#cb-pearl .ops-credential-name {\n  display: block;\n  min-width: 0;\n  color: var(--ink);\n  font: 600 13px/18px var(--mono);\n  white-space: nowrap;\n  overflow: hidden;\n  text-overflow: ellipsis;\n}");
  const html = render();
  expect(html).toContain('<table aria-label="Stored credentials"');
  expect([...html.matchAll(/data-label="([^"]+)"/g)].slice(0, 3).map(([, label]) => label))
    .toEqual(["Credential name", "Updated", "Actions"]);
  const aside = html.match(/<aside[^>]*>.*?<\/aside>/)?.[0];
  expect(aside).toMatch(/aria-labelledby="([^"]+)".*id="\1".*>Secret storage</);
  expect(aside).toContain("Secret values are never displayed.");
  expect(aside).not.toMatch(/(?:aria-live|aria-atomic|role)=/);
  expect(render()).toContain(new Date(record.updatedAt).toLocaleString());
  expect(render()).toContain("Unavailable");
  expect(render()).not.toContain("<input");
  bridge(async () => { throw new Error("offline"); });
  await click("Refresh");
  expect(render()).toContain("Refresh failed");
  expect(render()).toContain(record.name);
  for (const label of ["Add credential", "Update", "Delete"]) expect(find("button", label).disabled).toBe(true);
});

test("add and update clear passwords immediately and never echo bridge errors", async () => {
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
  expect(render()).not.toContain("<input");
  expect(find("button", "Update").disabled).toBe(true);
  await saving;
  expect(matched).toBe(true);
  expect(render()).toContain("Credential saved.");
  click("Update");
  expect(render()).not.toContain('name="name"');
  await submit("different", value);
  expect(names).toEqual(["new", record.name]);
  expect(render()).toContain("Could not save credential.");
  expect(render()).not.toContain(value);
  expect(render()).not.toContain("<input");
});

test("delete requires confirmation and ignores repeat clicks until the list reloads", async () => {
  const deleted: unknown[] = [];
  bridge(async (method, name) => {
    if (method === "Bridge.ListSecrets") return deleted.length ? [] : [record];
    if (method === "Bridge.DeleteSecret") deleted.push(name);
  });
  await refreshSettings();
  click("Delete");
  const cancelled = find("button", "Confirm delete").onClick;
  click("Cancel");
  await cancelled();
  expect(deleted).toEqual([]);
  click("Delete");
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
