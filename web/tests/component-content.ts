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
