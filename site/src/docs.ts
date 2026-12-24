import { readFile } from "node:fs/promises";
import { dirname, relative, resolve, sep } from "node:path";
import { marked, type Token, type Tokens } from "marked";
import { createRuntime, h } from "meowjsx";
import { renderToHtmlWithRuntime } from "meowjsx/web";
import { Callout, CalloutBody, CalloutTitle, createMeowtail } from "meowtail";

type CalloutTone = "note" | "tip" | "warning" | "danger";

const ADMONITIONS: Readonly<Record<string, { tone: CalloutTone; title: string }>> = {
  NOTE: { tone: "note", title: "Note" },
  TIP: { tone: "tip", title: "Tip" },
  WARNING: { tone: "warning", title: "Warning" },
  DANGER: { tone: "danger", title: "Danger" },
  CAUTION: { tone: "danger", title: "Caution" },
  IMPORTANT: { tone: "note", title: "Important" },
};

const ADMONITION_MARKER = /^\[!(NOTE|TIP|WARNING|DANGER|CAUTION|IMPORTANT)\](?:[ \t]+([^\n]*))?(?:\n|$)/i;

function stripAdmonitionMarker(tokens: Token[]): { tone: CalloutTone; title: string; bodyTokens: Token[] } | null {
  const first = tokens[0];
  if (!first || first.type !== "paragraph") return null;
  const paragraph = first as Tokens.Paragraph;
  const match = ADMONITION_MARKER.exec(paragraph.text);
  if (!match) return null;
  const spec = ADMONITIONS[match[1].toUpperCase()];
  if (!spec) return null;

  let remaining = match[0].length;
  const inlineTokens: Token[] = [];
  for (const child of paragraph.tokens ?? []) {
    if (remaining <= 0) {
      inlineTokens.push(child);
      continue;
    }
    if (remaining >= child.raw.length) {
      remaining -= child.raw.length;
      continue;
    }
    if (child.type !== "text") return null;
    const tail = child.raw.slice(remaining);
    inlineTokens.push({ type: "text", raw: tail, text: tail });
    remaining = 0;
  }

  const bodyTokens: Token[] = [];
  if (inlineTokens.length > 0) {
    const raw = inlineTokens.map((token) => token.raw).join("");
    bodyTokens.push({ ...paragraph, raw, text: raw, tokens: inlineTokens });
  }
  bodyTokens.push(...tokens.slice(1));
  return { tone: spec.tone, title: match[2]?.trim() || spec.title, bodyTokens };
}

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

export function renderDocMarkdown(body: string): string {
  const usedIds = new Set<string>();
  const counts = new Map<string, number>();
  let calloutCount = 0;
  let runtime: ReturnType<typeof createRuntime> | undefined;
  const renderer = new marked.Renderer();
  renderer.heading = function (token: Tokens.Heading): string {
    const text = this.parser.parseInline(token.tokens);
    const plain = text.replace(/<[^>]*>/g, "").replace(/&(?:amp|lt|gt|quot|#39);/g, "");
    const base = plain.toLowerCase().replace(/[^\p{L}\p{N}\p{M}_\-\s]/gu, "").replace(/ /g, "-");
    let id = base;
    let count = counts.get(base) ?? 0;
    while (usedIds.has(id)) id = `${base}-${++count}`;
    counts.set(base, count);
    usedIds.add(id);
    return `<h${token.depth} id="${id}">${text}</h${token.depth}>\n`;
  };
  renderer.blockquote = function (token: Tokens.Blockquote): string {
    const admonition = stripAdmonitionMarker(token.tokens);
    if (!admonition) return `<blockquote>\n${this.parser.parse(token.tokens)}</blockquote>\n`;
    const bodyHtml = this.parser.parse(admonition.bodyTokens);
    runtime ??= createRuntime({ plugins: [createMeowtail()] });
    let titleId = `callout-title-${++calloutCount}`;
    while (usedIds.has(titleId)) titleId = `callout-title-${++calloutCount}`;
    usedIds.add(titleId);
    const html = renderToHtmlWithRuntime(
      runtime,
      h(
        Callout,
        { tone: admonition.tone },
        h(CalloutTitle, { id: titleId }, admonition.title),
        bodyHtml ? h(CalloutBody, { dangerouslySetInnerHTML: { __html: bodyHtml } }) : null,
      ),
    );
    return `${html}\n`;
  };
  return marked.parse(body, { renderer, async: false });
}

export async function loadDocs(root: string): Promise<Doc[]> {
  return Promise.all(catalog.map(async ([slug, file, title, group]) => {
    const source = resolve(root, file);
    const markdown = rewriteMarkdown(await readFile(source, "utf8"), source, root);
    const body = markdown.replace(/^\s*#\s+[^\n]+\n+/, "");
    return { slug, title, group, markdown, html: renderDocMarkdown(body) };
  }));
}
