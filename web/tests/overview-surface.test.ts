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

test("interaction palette defines day and night states for the shared controls", () => {
  const css = read("../src/overview-surface.css");
  const palette = css.split("&::before")[0] ?? "";
  const [day = "", night = ""] = palette.split('&[data-appearance="night"]');
  for (const token of [
    "--glass-press", "--selection-hue", "--accent-soft", "--accent-hover", "--accent-press",
    "--tab-fill", "--tab-hover", "--tab-press", "--primary-hover", "--primary-press",
    "--selected-ink", "--selected-icon", "--tab-ink", "--focus",
    "--selected-row-muted", "--selected-row-soft", "--selected-row-bad",
  ]) {
    expect(day).toContain(`${token}:`);
    expect(night).toContain(`${token}:`);
  }
  expect(css).toMatch(/\.traffic-row\.is-selected\)\s*\{[^}]*background-color: var\(--accent-soft\);[^}]*box-shadow: none;/);
  expect(css).toMatch(/\.gw-tab\[aria-current\]\)\s*\{[^}]*background-color: var\(--tab-fill\);/);
  expect(css).toMatch(/\.gw-usage-window\)\s*\{\s*transition-property: box-shadow, color;/);
  expect(css).toContain("@media (prefers-reduced-motion: no-preference)");
  expect(css).not.toMatch(/transition:\s*all\b/);
});

test("reference data remains dev-only", () => {
  const main = read("../src/main.tsx");
  expect(main).not.toContain("reference-data");
  const requests = read("../src/blocks/requests-view.tsx");
  expect(requests).toContain("import.meta.env.DEV");
  expect(requests).toContain('import("../reference-data")');
});

test("Gateway Overview more-row buttons neutralize global button hover/press/shadow while keeping subtle feedback", () => {
  const css = read("../src/blocks/gateway.css");
  expect(css).toMatch(/#cb-pearl \.gw-more-row\s*\{[^}]*--control-hover:\s*transparent;[^}]*--control-press:\s*transparent;[^}]*--control-shadow:\s*none;/);
  expect(css).toMatch(/#cb-pearl \.gw-more-row:enabled:hover,\s*#cb-pearl \.gw-more-row:enabled:active\s*\{[^}]*background-color:\s*transparent;[^}]*box-shadow:\s*none;[^}]*color:\s*var\(--ink\);/);
  expect(css).toMatch(/#cb-pearl \.gw-more-row:enabled:hover \.ico\s*\{[^}]*transform:\s*translateX\(2px\);/);
});
