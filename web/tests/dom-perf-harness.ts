import { createRenderer, createRuntime, type RenderStrategy } from "meowjsx";

export interface TestDomNode {
  kind: "element" | "text" | "marker";
  tag?: string;
  text?: string;
  props: Record<string, unknown>;
  parent: TestDomNode | null;
  children: TestDomNode[];
  ownerDocument?: { defaultView: null };
  getBoundingClientRect?: () => { width: number; height: number };
}

export interface DomPerfCounts {
  creates: number;
  removes: number;
  inserts: number;
  textCreates: number;
  textWrites: number;
  propWrites: number;
}

export function createDomPerfHarness() {
  const counts: DomPerfCounts = {
    creates: 0,
    removes: 0,
    inserts: 0,
    textCreates: 0,
    textWrites: 0,
    propWrites: 0,
  };
  const resetCounts = () => {
    counts.creates = 0;
    counts.removes = 0;
    counts.inserts = 0;
    counts.textCreates = 0;
    counts.textWrites = 0;
    counts.propWrites = 0;
  };
  const strategy: RenderStrategy<TestDomNode> = {
    createText(value) {
      counts.textCreates++;
      return { kind: "text", text: value, props: {}, parent: null, children: [] };
    },
    setText(node, value) {
      counts.textWrites++;
      node.text = value;
    },
    createElement(tag) {
      counts.creates++;
      return {
        kind: "element",
        tag,
        props: {},
        parent: null,
        children: [],
        ownerDocument: { defaultView: null },
        getBoundingClientRect: () => ({ width: 800, height: 400 }),
      };
    },
    createMarker(kind) {
      return { kind: "marker", text: kind, props: {}, parent: null, children: [] };
    },
    getNextSibling(node) {
      if (!node.parent) return null;
      const idx = node.parent.children.indexOf(node);
      return idx >= 0 && idx + 1 < node.parent.children.length ? node.parent.children[idx + 1] : null;
    },
    insert(parent, node, before) {
      counts.inserts++;
      if (node.parent) {
        const oldIdx = node.parent.children.indexOf(node);
        if (oldIdx >= 0) node.parent.children.splice(oldIdx, 1);
      }
      node.parent = parent;
      if (before) {
        const idx = parent.children.indexOf(before);
        if (idx >= 0) {
          parent.children.splice(idx, 0, node);
          return;
        }
      }
      parent.children.push(node);
    },
    remove(node) {
      counts.removes++;
      if (!node.parent) return;
      const idx = node.parent.children.indexOf(node);
      if (idx >= 0) node.parent.children.splice(idx, 1);
      node.parent = null;
    },
    setProperty(node, name, value) {
      counts.propWrites++;
      node.props[name] = value;
    },
  };
  const runtime = createRuntime();
  const renderer = createRenderer(strategy, {
    invokeComponent: (component, props, contextScope) =>
      runtime.targetHooks.invokeComponent(component, props, contextScope),
    transformVNode: vnode => runtime.targetHooks.transformVNode(vnode),
    replacementFor: vnode => runtime.targetHooks.replacementFor(vnode),
  });
  const createRoot = (): TestDomNode => ({
    kind: "element",
    tag: "main",
    props: {},
    parent: null,
    children: [],
  });
  return { renderer, counts, resetCounts, createRoot };
}

export function findTestNodes(
  root: TestDomNode,
  match: (node: TestDomNode) => boolean,
): TestDomNode[] {
  const out: TestDomNode[] = [];
  const walk = (node: TestDomNode) => {
    if (match(node)) out.push(node);
    for (const child of node.children) walk(child);
  };
  walk(root);
  return out;
}

export function collectTestText(node: TestDomNode): string {
  if (node.kind === "text") return node.text ?? "";
  return node.children.map(collectTestText).join("");
}

export function hasClass(node: TestDomNode, className: string): boolean {
  const raw = String(node.props.class ?? node.props.className ?? "");
  return raw.split(/\s+/).includes(className);
}
