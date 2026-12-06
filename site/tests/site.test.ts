import { describe, expect, test } from "bun:test";
import { access, readFile, readdir } from "node:fs/promises";
import { resolve } from "node:path";
import { buildCrabbroSite } from "../build";
import { catalog, rewriteMarkdown } from "../src/docs";

const dist = resolve(import.meta.dir, "../dist");
async function htmlFiles(dir: string): Promise<string[]> {
  const entries = await readdir(dir, { withFileTypes: true });
  return (await Promise.all(entries.map(async (entry) => {
    const path = resolve(dir, entry.name);
    return entry.isDirectory() ? htmlFiles(path) : entry.name.endsWith(".html") ? [path] : [];
  }))).flat();
}

describe("documentation site", () => {
  test("builds all routes and rewrites local links", async () => {
    await buildCrabbroSite();
    for (const file of ["index.html", "404.html", "CNAME", "llms.txt", "llms-full.txt", "agents.md", ...catalog.flatMap(([slug]) => [`docs/${slug}/index.html`, `docs/${slug}.md`])]) await access(resolve(dist, file));
    expect(await readFile(resolve(dist, "CNAME"), "utf8")).toBe("crabbro.dev\n");
    const home = await readFile(resolve(dist, "index.html"), "utf8");
    const stylesheet = home.match(/<link\b[^>]*rel="stylesheet"[^>]*href="([^"]+)"/)?.[1];
    const logo = home.match(/<img\b[^>]*\bsrc="([^"]+\.png)"/)?.[1];
    const favicon = home.match(/<link\b[^>]*rel="icon"[^>]*href="([^"]+\.png)"/)?.[1];
    for (const asset of [stylesheet, logo, favicon]) {
      expect(asset).toBeDefined();
      await access(resolve(dist, asset!.replace(/^\//, "")));
    }
    expect(home).toContain("https://crabbro.dev");
    expect(home).toContain('<html lang="en"');
    for (const file of await htmlFiles(dist)) {
      const html = await readFile(file, "utf8");
      for (const [, href] of html.matchAll(/href="([^"]+)"/g)) {
        if (!/^(?:[a-z][a-z\d+.-]*:|\/|#)/i.test(href)) expect(href).not.toMatch(/\.md(?:[?#]|$)/);
      }
    }
  }, 120000);

  test("rewrites documentation links while preserving code", () => {
    const input = '[rules](../design/rules.md#top) [map](../../PROJECT-MAP.md) `x(y.md)`\n```md\n[a](b.md)\n```';
    const result = rewriteMarkdown(input, "/repo/docs/recipes/example.md", "/repo");
    expect(result).toContain("/docs/rules/#top");
    expect(result).toContain("https://github.com/lidessen/crabbro/blob/main/PROJECT-MAP.md");
    expect(result).toContain("`x(y.md)`");
    expect(result).toContain("[a](b.md)");
  });
});
