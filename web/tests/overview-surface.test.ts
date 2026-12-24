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

test("Gateway flat rows, sort headers, heading links, and inline disclosures never inherit lifted button chrome", () => {
  const surface = read("../src/overview-surface.css");
  const usageCss = read("../src/blocks/gateway/usage.css");
  const gatewayCss = read("../src/blocks/gateway.css");

  for (const token of [
    "--row-hover:",
    "--row-press:",
    "--row-expanded:",
    "--row-expanded-hover:",
    "--row-expanded-press:",
  ]) {
    expect(surface).toContain(token);
  }

  expect(surface).toMatch(
    /:where\(\.gw-usage-row,\s*\.gw-plan-row:not\(\.is-selected\),\s*\.gw-route-row:not\(\.is-selected\)\)\s*\{[^}]*--control-hover:\s*var\(--row-hover\);[^}]*--control-press:\s*var\(--row-press\);[^}]*--control-shadow:\s*none;/,
  );
  expect(surface).toMatch(
    /:where\(\.gw-usage-row-wrap\.is-expanded \.gw-usage-row\)\s*\{[^}]*--control-hover:\s*var\(--row-expanded-hover\);[^}]*--control-press:\s*var\(--row-expanded-press\);[^}]*--control-shadow:\s*none;[^}]*background-color:\s*var\(--row-expanded\);/,
  );
  expect(surface).toMatch(
    /:where\(\.gw-usage-sort-btn,\s*\.gw-pane-title-link,\s*\.gw-usage-disclosure summary,\s*\.gw-usage-disclosure a,\s*\.gw-usage-filter-clear\)\s*\{[^}]*--control-hover:\s*transparent;[^}]*--control-press:\s*transparent;[^}]*--control-shadow:\s*none;/,
  );
  expect(surface).toMatch(
    /:where\(\.gw-usage-search-clear\)\s*\{[^}]*--control-hover:\s*var\(--row-hover\);[^}]*--control-press:\s*var\(--row-press\);[^}]*--control-shadow:\s*none;/,
  );
  expect(surface).toMatch(
    /:where\(\.gw-usage-row\):focus-visible\s*\{[^}]*outline:\s*2px solid var\(--focus\);[^}]*outline-offset:\s*-2px;/,
  );

  // Usage rows use flat surface tokens rather than --sel, and brighten chevron on hover/active/expanded.
  expect(usageCss).not.toMatch(/\.gw-usage-row:hover\s*\{[^}]*background:\s*var\(--sel\)/);
  expect(usageCss).toMatch(/\.gw-usage-row:enabled:hover \.gw-usage-row-chevron,\s*#cb-pearl \.gw-usage-row:enabled:active \.gw-usage-row-chevron\s*\{[^}]*color:\s*var\(--ink\);/);
  expect(usageCss).toMatch(/\.gw-usage-row-wrap\.is-expanded \.gw-usage-row-chevron\s*\{[^}]*color:\s*var\(--aqua\);/);

  // Heading links get subtle icon feedback without button highlight/shadow.
  expect(gatewayCss).toMatch(/#cb-pearl \.gw-pane-title-link:enabled:hover \.ico\s*\{[^}]*color:\s*var\(--ink\);/);

  // Solid buttons, tabs, and inputs still retain their shared glass/shadow rules.
  expect(surface).toMatch(/:where\(\.gw-btn,\s*\.gw-link-btn,[\s\S]*?input,[\s\S]*?\)\s*\{[^}]*background-color:\s*var\(--glass\);[^}]*box-shadow:\s*var\(--shadow-rest\);/);
});
