import { describe, expect, test } from "bun:test";
import { resolve } from "node:path";
import { loadDocs, renderDocMarkdown } from "../src/docs";

const repoRoot = resolve(import.meta.dir, "../..");

describe("markdown admonitions", () => {
  test("renders supported markers with meowtail Callout tones and default titles", () => {
    const cases: Array<[string, string, string]> = [
      ["NOTE", "note", "Note"],
      ["TIP", "tip", "Tip"],
      ["WARNING", "warning", "Warning"],
      ["DANGER", "danger", "Danger"],
      ["CAUTION", "danger", "Caution"],
      ["IMPORTANT", "note", "Important"],
    ];

    for (const [marker, tone, title] of cases) {
      const html = renderDocMarkdown(`> [!${marker}]\n> Body text.`);
      expect(html).toContain("<aside");
      expect(html).toContain('data-slot="callout"');
      if (tone === "note") {
        expect(html).toMatch(/data-option-callout-tone="note"/);
      } else {
        expect(html).toContain(`data-option-callout-tone="${tone}"`);
      }
      expect(html).toContain('data-slot="callout-title"');
      expect(html).toContain(`>${title}</strong>`);
      expect(html).toContain('data-slot="callout-body"');
      expect(html).toContain("<p>Body text.</p>");
      expect(html).not.toContain("<blockquote>");
    }
  });

  test("supports case-insensitive markers and custom titles with HTML escaping", () => {
    const custom = renderDocMarkdown("> [!warning] Trust & Safety <Check>\n> Be careful.");
    expect(custom).toContain('data-option-callout-tone="warning"');
    expect(custom).toContain("Trust &amp; Safety &lt;Check&gt;");
    expect(custom).not.toContain("Trust & Safety <Check>");

    const blankCustom = renderDocMarkdown("> [!tip]   \n> Lowercase works.");
    expect(blankCustom).toContain('data-option-callout-tone="tip"');
    expect(blankCustom).toContain(">Tip</strong>");
    expect(blankCustom).toContain("<p>Lowercase works.</p>");
  });

  test("renders inline markdown, links, reference links, and blocks without double-escaping", () => {
    const md = [
      "> [!NOTE]",
      "> Use `crabbro mitm enable` with **care** and see [rules](/docs/rules/) or [ref][r].",
      ">",
      "> - First item",
      "> - Second item",
      "",
      "[r]: https://example.com/path?a=1&b=2",
    ].join("\n");

    const html = renderDocMarkdown(md);
    expect(html).toContain("<code>crabbro mitm enable</code>");
    expect(html).toContain("<strong>care</strong>");
    expect(html).toContain('<a href="/docs/rules/">rules</a>');
    expect(html).toContain('<a href="https://example.com/path?a=1&amp;b=2">ref</a>');
    expect(html).toContain("<ul>");
    expect(html).toContain("<li>First item</li>");
    expect(html).not.toContain("&lt;code&gt;");
    expect(html).not.toContain("&lt;strong&gt;");
    expect(html).not.toContain("&amp;amp;");
  });

  test("leaves ordinary blockquotes and non-admonition syntax untouched", () => {
    const html = renderDocMarkdown("> Regular quote.\n\n> [!NOTE]no-space");
    expect(html).toContain("<blockquote>\n<p>Regular quote.</p>\n</blockquote>");
    expect(html).toContain("<blockquote>\n<p>[!NOTE]no-space</p>\n</blockquote>");
    expect(html).not.toContain('data-slot="callout"');
  });

  test("assigns unique matching aria-labelledby and title ids across multiple callouts", () => {
    const html = renderDocMarkdown(
      "> [!NOTE]\n> First.\n\n> [!TIP]\n> Second.\n\n> [!WARNING] Heads up\n> Third.",
    );
    const labelledBy = [...html.matchAll(/aria-labelledby="([^"]+)"/g)].map((m) => m[1]);
    const titleIds = [...html.matchAll(/data-slot="callout-title"[^>]*id="([^"]+)"|id="([^"]+)"[^>]*data-slot="callout-title"/g)].map(
      (m) => m[1] ?? m[2],
    );

    expect(labelledBy).toHaveLength(3);
    expect(titleIds).toHaveLength(3);
    expect(new Set(labelledBy).size).toBe(3);
    expect(titleIds).toEqual(labelledBy);
  });

  test("preserves heading IDs and renders title-only or blank-line-separated admonitions", () => {
    const md = [
      "## Section",
      "",
      "## Section",
      "",
      "> [!DANGER]",
      ">",
      "> Separated body.",
      "",
      "> [!CAUTION] Title only",
    ].join("\n");

    const html = renderDocMarkdown(md);
    expect(html).toContain('<h2 id="section">Section</h2>');
    expect(html).toContain('<h2 id="section-1">Section</h2>');
    expect(html).toContain("<p>Separated body.</p>");
    expect(html).toContain(">Title only</strong>");
  });

  test("prevents ID collisions between headings and callout titles in either order", () => {
    const md = [
      "## Callout title 1",
      "",
      "> [!NOTE] First callout",
      "> Body one.",
      "",
      "## Callout title 1",
      "",
      "> [!TIP] Second callout",
      "> Body two.",
      "",
      "## Callout title 2",
      "",
      "## Callout title 3",
    ].join("\n");

    const html = renderDocMarkdown(md);
    const allIds = [...html.matchAll(/\bid="([^"]+)"/g)].map((m) => m[1]);
    expect(new Set(allIds).size).toBe(allIds.length);

    const calloutPairs = [
      ...html.matchAll(/<aside[^>]*aria-labelledby="([^"]+)"[^>]*data-slot="callout"[^>]*>[\s\S]*?<strong[^>]*id="([^"]+)"[^>]*data-slot="callout-title"[^>]*>([^<]+)<\/strong>/g),
    ];
    expect(calloutPairs).toHaveLength(2);
    for (const [, labelledBy, titleId, titleText] of calloutPairs) {
      expect(labelledBy).toBe(titleId);
      expect(["First callout", "Second callout"]).toContain(titleText);
      const ownerTag = [...html.matchAll(new RegExp(`<([a-z0-9]+)\\b[^>]*\\bid="${titleId}"[^>]*>`, "gi"))];
      expect(ownerTag).toHaveLength(1);
      expect(ownerTag[0][1].toLowerCase()).toBe("strong");
    }

    const headingBeforeCallout = renderDocMarkdown("## Callout title 1\n\n> [!NOTE]\n> After heading.");
    const headingAfterCallout = renderDocMarkdown("> [!NOTE]\n> Before heading.\n\n## Callout title 1");
    for (const sample of [headingBeforeCallout, headingAfterCallout]) {
      const ids = [...sample.matchAll(/\bid="([^"]+)"/g)].map((m) => m[1]);
      expect(ids).toHaveLength(2);
      expect(new Set(ids).size).toBe(2);
      const labelledBy = sample.match(/aria-labelledby="([^"]+)"/)?.[1];
      const titleId = sample.match(/<strong[^>]*id="([^"]+)"[^>]*data-slot="callout-title"/)?.[1];
      expect(labelledBy).toBeDefined();
      expect(labelledBy).toBe(titleId);
    }
  });

  test("renders admonitions in https-and-mitm.md and start-here.md while keeping raw markdown", async () => {
    const docs = await loadDocs(repoRoot);
    const httpsDoc = docs.find((doc) => doc.slug === "https-and-mitm");
    const startDoc = docs.find((doc) => doc.slug === "start-here");

    expect(httpsDoc).toBeDefined();
    expect(httpsDoc!.markdown).toContain("> [!WARNING]");
    expect(httpsDoc!.markdown).toContain("> [!NOTE]");
    expect(httpsDoc!.html).toContain('data-option-callout-tone="warning"');
    expect(httpsDoc!.html).toContain('data-option-callout-tone="note"');
    expect(httpsDoc!.html).toContain("<code>crabbro mitm install-ca</code>");
    expect(httpsDoc!.html).toContain("Deny takes precedence over allow");
    expect(httpsDoc!.html).toContain("Installing the root CA changes system trust");
    const httpsIds = [...httpsDoc!.html.matchAll(/aria-labelledby="([^"]+)"/g)].map((m) => m[1]);
    expect(httpsIds).toHaveLength(2);
    expect(new Set(httpsIds).size).toBe(2);

    expect(startDoc).toBeDefined();
    expect(startDoc!.markdown).toContain("> [!NOTE]");
    expect(startDoc!.html).toContain('data-slot="callout"');
    expect(startDoc!.html).toContain("Safe by default");
    expect(startDoc!.html).toContain("does not trust the MITM CA or change the system proxy");
  });
});
