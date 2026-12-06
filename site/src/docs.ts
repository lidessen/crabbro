import { readFile } from "node:fs/promises";
import { dirname, relative, resolve, sep } from "node:path";
import { marked, type Tokens } from "marked";

export const groups = ["Getting Started", "Reference", "Architecture"] as const;
export const catalog = [
  ["start-here", "site/content/en/start-here.md", "Quick Start", "Getting Started"],
  ["https-and-mitm", "site/content/en/https-and-mitm.md", "HTTPS, MITM & WebSockets", "Getting Started"],
  ["claude-code-offload", "docs/recipes/claude-code-offload.md", "Claude Code Offload", "Getting Started"],
  ["cli-reference", "site/content/en/cli-reference.md", "CLI Reference", "Reference"],
  ["rules", "docs/design/rules.md", "YAML Rules & Pipelines", "Reference"],
  ["gateway", "docs/design/gateway.md", "LLM & Decision Gateway", "Reference"],
  ["plugins", "docs/design/plugins.md", "Plugin Host & SDK", "Architecture"],
  ["ui-api", "docs/design/ui-api.md", "Control API & Desktop UI", "Architecture"],
  ["inspect", "docs/design/inspect.md", "Capture & Inspection Scope", "Architecture"],
  ["local-endpoints", "docs/design/local-endpoints.md", "Local Endpoint Discovery", "Architecture"],
] as const;

export interface Doc { slug: string; title: string; group: string; markdown: string; html: string; }

export function rewriteTarget(target: string, source: string, root: string): string {
  if (/^(?:[a-z][a-z\d+.-]*:|\/\/|\/|#)/i.test(target)) return target;
  const match = /^([^?#]*)(.*)$/.exec(target)!;
  if (!/\.md$/i.test(match[1])) return target;
  const path = relative(root, resolve(dirname(source), decodeURI(match[1]))).split(sep).join("/");
  const doc = catalog.find((entry) => entry[1] === path);
  return (doc ? `/docs/${doc[0]}/` : `https://github.com/lidessen/crabbro/blob/main/${path}`) + match[2];
}

export function rewriteMarkdown(markdown: string, source: string, root: string): string {
  let fence: { char: string; length: number } | undefined;
  return markdown.split("\n").map((line) => {
    const marker = /^ {0,3}(`{3,}|~{3,})/.exec(line);
    if (marker) {
      if (!fence) fence = { char: marker[1][0], length: marker[1].length };
      else if (marker[1][0] === fence.char && marker[1].length >= fence.length && /^\s*$/.test(line.slice(marker[0].length))) fence = undefined;
      return line;
    }
    if (fence) return line;
    const rewrite = (part: string) => part
      .replace(/(!?\[[^\]]*\]\(\s*<?)([^\s)>]+)(>?[^)]*\))/g, (_, a: string, target: string, b: string) => a + rewriteTarget(target, source, root) + b)
      .replace(/^(\s*\[[^\]]+\]:\s*<?)([^\s>]+)(.*)$/, (_, a: string, target: string, b: string) => a + rewriteTarget(target, source, root) + b);
    const runs = [...line.matchAll(/`+/g)];
    let output = "", cursor = 0;
    for (let i = 0; i < runs.length; i++) {
      const open = runs[i];
      const end = runs.findIndex((run, j) => j > i && run[0].length === open[0].length);
      if (end < 0) continue;
      const close = runs[end];
      output += rewrite(line.slice(cursor, open.index)) + line.slice(open.index, close.index! + close[0].length);
      cursor = close.index! + close[0].length;
      i = end;
    }
    return output + rewrite(line.slice(cursor));
  }).join("\n");
}

export async function loadDocs(root: string): Promise<Doc[]> {
  return Promise.all(catalog.map(async ([slug, file, title, group]) => {
    const source = resolve(root, file);
    const markdown = rewriteMarkdown(await readFile(source, "utf8"), source, root);
    const body = markdown.replace(/^\s*#\s+[^\n]+\n+/, "");
    const counts = new Map<string, number>();
    const renderer = new marked.Renderer();
    renderer.heading = function (token: Tokens.Heading): string {
      const text = this.parser.parseInline(token.tokens);
      const plain = text.replace(/<[^>]*>/g, "").replace(/&(?:amp|lt|gt|quot|#39);/g, "");
      const base = plain.toLowerCase().replace(/[^\p{L}\p{N}\p{M}_\-\s]/gu, "").replace(/ /g, "-");
      let id = base;
      let count = counts.get(base) ?? 0;
      while (counts.has(id)) id = `${base}-${++count}`;
      counts.set(base, count);
      counts.set(id, counts.get(id) ?? 0);
      return `<h${token.depth} id="${id}">${text}</h${token.depth}>\n`;
    };
    return { slug, title, group, markdown, html: await marked.parse(body, { renderer }) };
  }));
}
