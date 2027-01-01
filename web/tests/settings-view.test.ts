import { afterEach, expect, test } from "bun:test";
import { createRuntime, type VNode } from "meowjsx";
import { createWebRenderer } from "meowjsx/web";
import type { SecretSummary } from "../src/bridge";
import { componentContent } from "./component-content";
import { activeView } from "../src/navigation";
import {
  clearSettingsTransientState,
  isValidCredentialName,
  refreshSettings,
  resolveCredentialProvider,
  resolveSecretPlanProvider,
  setSettingsSearch,
  SettingsView,
} from "../src/blocks/settings-view";

const renderer = createWebRenderer(createRuntime());
const render = () => renderer.renderToHtml(SettingsView());

const primaryRecord: SecretSummary = {
  name: "anthropic-primary",
  updatedAt: "2026-12-22T10:15:00Z",
  sizeBytes: 108,
  gatewayPlans: [
    { id: "anthropic-work", provider: "anthropic", role: "apiKey" },
    { id: "anthropic-personal", provider: "anthropic", role: "session" },
  ],
};

const multiBrandRecord: SecretSummary = {
  name: "shared-gateway-key",
  updatedAt: "2026-12-16T14:50:00Z",
  sizeBytes: 64,
  gatewayPlans: [
    { id: "deepseek", provider: "deepseek", role: "apiKey" },
    { id: "zenmux", provider: "zenmux", role: "hostId" },
  ],
};

const unreferencedRecord: SecretSummary = {
  name: "anthropic-unlinked",
  updatedAt: "2026-12-14T08:12:00Z",
  sizeBytes: 48,
  gatewayPlans: [],
};

const unknownPlansRecord: SecretSummary = {
  name: "openai-legacy",
  updatedAt: "2026-12-10T19:45:00Z",
  sizeBytes: 72,
  gatewayPlans: null,
};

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

function resolveProp(value: unknown): unknown {
  if (value && typeof value === "object" && "value" in value) {
    return (value as { value: unknown }).value;
  }
  return value;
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
    if ("value" in node) return visit((node as { value: unknown }).value);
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
    const aria = resolveProp(vnode.props?.["aria-label"]);
    if (aria === label) return true;
    const children = typeof vnode.type === "function" ? componentContent(vnode) : vnode.props?.children;
    return [children].flat().includes(label);
  }).props as Record<string, any>;
}

function findRow(name: string) {
  return findNode(vnode => vnode.type === "button" && vnode.props?.["data-credential"] === name).props as Record<string, any>;
}

function hasErrorFeedback(): boolean {
  const html = render();
  const stripTags = (value: string) => value.replace(/<[^>]*>/g, "").trim();
  const hasContent = (pattern: RegExp) =>
    [...html.matchAll(pattern)].some(match => stripTags(match[1]).length > 0);
  return (
    hasContent(/<[^>]*\brole="alert"[^>]*>([\s\S]*?)<\/[^>]+>/g) ||
    hasContent(/<[^>]*\bclass="[^"]*\bops-error\b[^"]*"[^>]*>([\s\S]*?)<\/[^>]+>/g)
  );
}

function click(label: string) {
  const button = find("button", label);
  expect(!!resolveProp(button.disabled)).toBe(false);
  return button.onClick();
}

function clickRow(name: string) {
  const button = findRow(name);
  expect(!!resolveProp(button.disabled)).toBe(false);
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

test("validates credential names against internal/secret/store.go ValidRef rules", () => {
  expect(isValidCredentialName("anthropic-primary")).toBe(true);
  expect(isValidCredentialName("openai_work.v2")).toBe(true);
  expect(isValidCredentialName("a".repeat(64))).toBe(true);

  for (const invalid of [
    "",
    "a".repeat(65),
    "anthropic/primary",
    "Anthropic-Key",
    "bad..name",
    ".leading-dot",
    "-leading-dash",
    "has space",
  ]) {
    expect(isValidCredentialName(invalid), invalid).toBe(false);
  }
});

test("resolves brand only from confirmed gatewayPlans and never guesses from credential name or omitted provider", () => {
  expect(resolveCredentialProvider(primaryRecord)).toBe("anthropic");
  expect(resolveCredentialProvider(multiBrandRecord)).toBeNull();
  expect(resolveCredentialProvider(unreferencedRecord)).toBeNull();
  expect(resolveCredentialProvider(unknownPlansRecord)).toBeNull();
  expect(
    resolveCredentialProvider({
      name: "openai-key",
      updatedAt: "2026-12-10T00:00:00Z",
      sizeBytes: 10,
      gatewayPlans: [{ id: "custom-relay", provider: "", role: "apiKey" }],
    }),
  ).toBeNull();

  // Go omitempty omits empty provider; Settings must treat omitted provider as unconfirmed
  // and never fall back to guessing brand from brand-like raw plan IDs.
  expect(resolveSecretPlanProvider({ id: "deepseek-relay", role: "apiKey" })).toBeNull();
  expect(resolveSecretPlanProvider({ id: "deepseek", role: "apiKey" })).toBeNull();
  expect(resolveSecretPlanProvider({ id: "deepseek-relay", provider: "   ", role: "apiKey" })).toBeNull();
  expect(
    resolveCredentialProvider({
      name: "deepseek-relay-key",
      updatedAt: "2026-12-10T00:00:00Z",
      sizeBytes: 10,
      gatewayPlans: [{ id: "deepseek-relay", role: "apiKey" }],
    }),
  ).toBeNull();
  expect(
    resolveCredentialProvider({
      name: "mixed-confirmed-unconfirmed",
      updatedAt: "2026-12-10T00:00:00Z",
      sizeBytes: 10,
      gatewayPlans: [
        { id: "deepseek", provider: "deepseek", role: "apiKey" },
        { id: "deepseek-relay", role: "session" },
      ],
    }),
  ).toBeNull();
});

test("renders unconfirmed provider neutrally with verbatim IDs instead of guessing a brand", async () => {
  const relayRecord: SecretSummary = {
    name: "deepseek-relay-key",
    updatedAt: "2026-12-18T12:00:00Z",
    sizeBytes: 56,
    gatewayPlans: [
      { id: "deepseek-relay", role: "apiKey" },
      { id: "deepseek", role: "session" },
    ],
  };
  bridge(async () => [relayRecord]);
  await refreshSettings();

  const html = render();
  expect(html).toContain('data-provider="unknown"');
  expect(html).not.toContain("is-deepseek");
  expect(html).toContain(">deepseek-relay<");
  expect(html).toContain(">deepseek<");
  expect(html).not.toContain(">DeepSeek<");
});

test("lists credential metadata, renders Gateway plans and roles, and preserves stale rows without allowing writes", async () => {
  bridge(async () => null);
  await refreshSettings();
  expect(render()).not.toContain("data-credential=");

  const longName = "a".repeat(64);
  bridge(async () => [
    primaryRecord,
    multiBrandRecord,
    unreferencedRecord,
    unknownPlansRecord,
    { name: longName, updatedAt: "", sizeBytes: 12, gatewayPlans: [] },
  ]);
  await click("Refresh credentials");

  const html = render();
  expect(html).toContain('aria-label="Stored credentials"');
  expect(html).toContain("Anthropic · work");
  expect(html).toContain("Anthropic · personal");
  expect(html).toContain("API key");
  expect(html).toContain("Session");
  expect(html).toContain('type="search"');
  expect(html).not.toContain('type="password"');
  expect(html).not.toContain("Confirm delete");

  clickRow(multiBrandRecord.name);
  const multiHtml = render();
  expect(multiHtml).toContain("DeepSeek");
  expect(multiHtml).toContain("ZenMux");
  expect(multiHtml).toContain("Host ID");

  // Empty gatewayPlans says no Gateway plans reference it; null/omitted says references unavailable.
  clickRow(unreferencedRecord.name);
  const emptyPlansHtml = render();
  expect(emptyPlansHtml).toContain("No Gateway plans reference this credential.");
  expect(emptyPlansHtml.toLowerCase()).not.toContain("unused");

  clickRow(unknownPlansRecord.name);
  const unknownPlansHtml = render();
  expect(unknownPlansHtml).toContain("Plan references are unavailable for this credential.");

  // Stale refresh preserves list for inspection while disabling writes.
  bridge(async () => { throw new Error("offline"); });
  await click("Refresh credentials");
  const staleHtml = render();
  expect(staleHtml).toContain("Refresh failed");
  expect(staleHtml).toContain(primaryRecord.name);
  expect(!!resolveProp(find("button", "Add").disabled)).toBe(true);
  expect(!!resolveProp(find("button", "Replace value").disabled)).toBe(true);
  expect(!!resolveProp(find("button", "Refresh credentials").disabled)).toBe(false);
});

test("add validates ValidRef and replace clears passwords immediately without echoing bridge errors", async () => {
  const value = crypto.randomUUID();
  const names: unknown[] = [];
  let matched = false;
  bridge(async (method, name, input) => {
    if (method === "Bridge.ListSecrets") return [primaryRecord];
    if (method !== "Bridge.SaveSecret") throw new Error("Unexpected call");
    names.push(name);
    matched = input === value;
    if (name === primaryRecord.name) throw new Error(value);
  });
  await refreshSettings();

  expect(hasErrorFeedback()).toBe(false);
  click("Add");
  expect(hasErrorFeedback()).toBe(false);
  expect(render()).toContain('type="password"');
  expect(render()).toContain('autocomplete="new-password"');

  await submit("anthropic/primary", value);
  expect(names).toEqual([]);
  expect(hasErrorFeedback()).toBe(true);

  await submit(primaryRecord.name, value);
  expect(names).toEqual([]);
  expect(hasErrorFeedback()).toBe(true);

  const saving = submit(" openai-new ", value);
  expect(render()).not.toContain('type="password"');
  expect(!!resolveProp(find("button", "Add").disabled)).toBe(true);
  await saving;
  expect(matched).toBe(true);
  expect(hasErrorFeedback()).toBe(false);
  expect(names).toEqual(["openai-new"]);

  click("Replace value");
  const replaceHtml = render();
  expect(replaceHtml).toContain('type="password"');
  expect(replaceHtml).not.toContain('name="name"');

  await submit("different", value);
  expect(names).toEqual(["openai-new", primaryRecord.name]);
  const errHtml = render();
  expect(hasErrorFeedback()).toBe(true);
  expect(errHtml).not.toContain(value);
  expect(errHtml).not.toContain('type="password"');
});

test("delete shows target and affected plans, requires confirmation, and ignores repeat clicks", async () => {
  const deleted: unknown[] = [];
  bridge(async (method, name) => {
    if (method === "Bridge.ListSecrets") return deleted.length ? [] : [primaryRecord];
    if (method === "Bridge.DeleteSecret") deleted.push(name);
  });
  await refreshSettings();

  click("Delete credential…");
  const confirmHtml = render();
  expect(confirmHtml).toContain(primaryRecord.name);
  expect(confirmHtml).toContain("Affected Gateway plans");
  expect(confirmHtml).toContain("Anthropic · work");
  expect(confirmHtml).toContain("Anthropic · personal");

  const cancelled = find("button", "Confirm delete").onClick;
  click("Cancel");
  await cancelled();
  expect(deleted).toEqual([]);
  expect(render()).toContain("Replace value");

  click("Delete credential…");
  const confirm = find("button", "Confirm delete").onClick;
  const deleting = confirm();
  expect(!!resolveProp(find("button", "Refresh credentials").disabled)).toBe(true);
  await Promise.all([deleting, confirm()]);
  expect(deleted).toEqual([primaryRecord.name]);
  expect(render()).not.toContain(primaryRecord.name);
});

test("an older refresh cannot overwrite a newer credential list", async () => {
  const delayed = Promise.withResolvers<unknown>();
  let first = true;
  bridge(async () => {
    if (first) {
      first = false;
      return delayed.promise;
    }
    return [primaryRecord];
  });
  const older = refreshSettings();
  await refreshSettings();
  delayed.resolve([]);
  await older;
  expect(render()).toContain(primaryRecord.name);
});

test("searching and refreshing preserve active editing, keyboard arrows move selection, and leaving clears state", async () => {
  bridge(async () => [primaryRecord, multiBrandRecord]);
  await refreshSettings();

  // Keyboard ArrowDown / ArrowUp move row selection.
  findRow(primaryRecord.name).onKeyDown({ key: "ArrowDown", preventDefault() {} });
  expect(resolveProp(findRow(multiBrandRecord.name)["aria-pressed"])).toBe("true");
  findRow(multiBrandRecord.name).onKeyDown({ key: "ArrowUp", preventDefault() {} });
  expect(resolveProp(findRow(primaryRecord.name)["aria-pressed"])).toBe("true");

  click("Replace value");
  expect(render()).toContain(`aria-label="Replace value for ${primaryRecord.name}"`);

  // Filtering preserves active Replace value form.
  setSettingsSearch("shared");
  const filteredHtml = render();
  expect(filteredHtml).toContain(`aria-label="Replace value for ${primaryRecord.name}"`);
  expect(resolveProp(find("input", "Filter credentials").value)).toBe("shared");

  // Refreshing while editing preserves active Replace value form.
  await refreshSettings();
  expect(render()).toContain(`aria-label="Replace value for ${primaryRecord.name}"`);

  // Non-matching search shows Clear filter without losing active Replace form.
  setSettingsSearch("does-not-exist");
  const noMatchHtml = render();
  expect(noMatchHtml).toContain('aria-label="Clear filter"');
  expect(noMatchHtml).toContain(`aria-label="Replace value for ${primaryRecord.name}"`);

  click("Clear filter");
  expect(render()).not.toContain('aria-label="Clear filter"');

  // Leaving Settings clears active editor and search query.
  setSettingsSearch("shared");
  activeView.value = "gateway";
  await Promise.resolve();
  const afterLeave = render();
  expect(afterLeave).not.toContain('type="password"');
  expect(resolveProp(find("input", "Filter credentials").value)).toBe("");
  expect(afterLeave).not.toContain('aria-label="Clear filter"');
});
