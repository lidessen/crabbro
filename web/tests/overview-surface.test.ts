import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";

const read = (path: string) => readFileSync(new URL(path, import.meta.url), "utf8");

test("approved overview surface is promoted statically as the production default", () => {
  const css = read("../src/overview-surface.css");
  expect(css).not.toContain("data-overview-surface");
  expect(css).not.toContain("#app[data-overview-surface]");

  const tokens = [
    "--glass", "--glass-quiet", "--highlight", "--shadow-rest", "--shadow-active",
    "--accent-soft", "--accent-hover", "--line", "--mark", "--ink", "--muted",
    "--soft", "--ink-disabled", "--aqua", "--bad", "--focus", "--gutter",
  ];
  const root = css.split("#app #cb-pearl {")[1]?.split("&::before")[0] ?? "";
  for (const token of tokens) {
    expect(root).toContain(`${token}:`);
  }
  expect(root).toContain('&[data-appearance="night"]');
  for (const marker of [".gw-overview", ".gw-hero", ".gw-metrics-row", ".gw-split", ".gw-row", ".gw-btn"]) {
    expect(css).toContain(marker);
  }
  expect(css).toContain("@media (max-width: 960px)");

  const main = read("../src/main.tsx");
  const stylesAt = main.indexOf('import "./styles.css";');
  const surfaceAt = main.indexOf('import "./overview-surface.css";');
  expect(stylesAt).toBeGreaterThanOrEqual(0);
  expect(surfaceAt).toBeGreaterThan(stylesAt);
  expect(main).not.toContain("overview-surface.ts");
  expect(main).not.toMatch(/installOverviewSurface|surfaceRequested|data-overview-surface/);
});

test("reference data remains dev-only", () => {
  const main = read("../src/main.tsx");
  expect(main).not.toContain("reference-data");
  const requests = read("../src/blocks/requests-view.tsx");
  expect(requests).toContain("import.meta.env.DEV");
  expect(requests).toContain('import("../reference-data")');
});
