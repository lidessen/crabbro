import type { Child } from "meowjsx";

export function WorkbenchPanel({ title, children }: { title: string; children: Child }) {
  return <section class="workbench-panel">
    <h3>{title}</h3>
    <div>{children}</div>
  </section>;
}
