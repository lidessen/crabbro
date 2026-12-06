import { copyFile, mkdir, readFile, writeFile } from "node:fs/promises";
import { resolve } from "node:path";
import { spawnSync } from "node:child_process";
import { themeAttributes } from "meowcss";
import { buildSite, docsTheme } from "meowpress/build";
import { loadDocs } from "./src/docs";
import { createSiteConfig } from "./site.config";

export async function buildCrabbroSite(): Promise<void> {
  const root = resolve(import.meta.dir, "..");
  const dist = resolve(import.meta.dir, "dist");
  const assetsDir = resolve(import.meta.dir, "content/assets");
  await mkdir(assetsDir, { recursive: true });
  const source = resolve(root, "assets/logos/crabbro-crab-coral.png");
  for (const [name, size] of [["logo.png", "256"], ["favicon.png", "64"]]) {
    const output = resolve(assetsDir, name);
    await copyFile(source, output);
    const result = spawnSync("/usr/bin/sips", ["-Z", size, output], { stdio: "ignore" });
    if (result.error) throw result.error;
    if (result.status !== 0) throw new Error(`Failed to resize ${name}: sips exited ${result.status}`);
  }
  await buildSite(createSiteConfig(await loadDocs(root)));
  const index = await readFile(resolve(dist, "index.html"), "utf8");
  const stylesheet = index.match(/<link\b[^>]*rel="stylesheet"[^>]*href="([^"]+)"/)?.[1];
  if (!stylesheet) throw new Error("Generated site stylesheet is missing");
  const favicon = index.match(/<link\b[^>]*rel="icon"[^>]*href="([^"]+)"/)?.[1];
  const rootAsset = (href: string) => `/${href.replace(/^\.?\/+/, "")}`;
  const attrs = Object.entries(themeAttributes(docsTheme)).map(([key, value]) => `${key}="${value.replaceAll("&", "&amp;").replaceAll('"', "&quot;")}"`).join(" ");
  await writeFile(resolve(dist, "404.html"), `<!doctype html><html lang="en" ${attrs}><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Page not found | Crabbro</title><link rel="stylesheet" href="${rootAsset(stylesheet)}">${favicon ? `<link rel="icon" href="${rootAsset(favicon)}">` : ""}</head><body><main class="docs-home"><h1>Page not found</h1><p>The requested Crabbro documentation page does not exist.</p><a class="docs-hero-link" href="/">Back to Crabbro home</a></main></body></html>\n`);
  await writeFile(resolve(dist, "CNAME"), "crabbro.dev\n");
}
if (import.meta.main) await buildCrabbroSite();
