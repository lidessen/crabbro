import type { VNode } from "meowjsx";
import { unwrap } from "meowjsx/signal";
import { Callout, CalloutBody, CalloutTitle, Table, type TableProps } from "meowtail/components";

// Event-handler tests walk the supplied content. Markup tests render it through
// meowjsx so component parts, refs, and context are resolved normally.
export function componentContent(node: VNode): unknown {
  if (node.type === Table) return unwrap((node.props as TableProps).rows).flatMap(row => row.cells);
  if (node.type === Callout || node.type === CalloutBody || node.type === CalloutTitle) {
    return node.props?.children;
  }
  return (node.type as (props?: unknown) => unknown)(node.props ?? {});
}

/** Resolve reactive Signal props on a VNode for static test tree assertions. */
export function snapshotVNode(node: VNode): VNode {
  if (!node.props) return node;
  let changed = false;
  const resolved: Record<string, unknown> = {};
  for (const [key, val] of Object.entries(node.props)) {
    if (key === "children" || typeof val === "function") {
      resolved[key] = val;
    } else {
      const next = unwrap(val);
      if (next !== val) changed = true;
      resolved[key] = next;
    }
  }
  return changed ? { ...node, props: resolved } : node;
}
