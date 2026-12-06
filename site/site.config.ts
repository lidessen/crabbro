import { resolve } from "node:path";
import { meowDocs, type DocsSiteOptions, type ResolvedSiteConfig } from "meowpress/build";
import { loadDocs, type Doc } from "./src/docs";

export function createSiteConfig(preloaded?: Doc[]): ResolvedSiteConfig {
  return meowDocs({
    content: resolve(import.meta.dir, "content"),
    outputDirectory: resolve(import.meta.dir, "dist"),
    skillsDirectory: resolve(import.meta.dir),
    includeProjectSkills: false,
    site: { name: "Crabbro", id: "crabbro", url: "https://crabbro.dev", description: "Local HTTP/MITM proxy and multi-protocol LLM/Decision gateway for agents.", repositorySourceUrl: "https://github.com/lidessen/crabbro/tree/main" },
    agentGuide: "Install with ./scripts/install.sh. Run crabbro daemon start, crabbro record start, crabbro requests search, crabbro rules from req_1, and crabbro verify replay req_1.",
    docs: async (): Promise<DocsSiteOptions> => {
      const docs = preloaded ?? await loadDocs(resolve(import.meta.dir, ".."));
      return {
        favicon: "favicon.png", logo: "logo.png",
        utilityLinks: [{ label: "llms.txt", href: "/llms.txt" }, { label: "GitHub", href: "https://github.com/lidessen/crabbro", external: true, icon: "github" }],
        locales: [{
          tag: "en", label: "English", segment: "", description: "Local HTTP/MITM proxy and multi-protocol LLM/Decision gateway for agents",
          nav: [{ label: "Quick Start", href: "/docs/start-here/" }, { label: "CLI Reference", href: "/docs/cli-reference/" }, { label: "Gateway", href: "/docs/gateway/" }, { label: "Architecture", href: "/docs/plugins/" }],
          home: {
            hero: { logo: { src: "logo.png", alt: "Crabbro logo" }, title: "Crabbro", subtitle: "Local HTTP/MITM proxy and multi-protocol LLM/Decision gateway for agents", install: "./scripts/install.sh\ncrabbro daemon start\ncrabbro mitm install-ca", actions: [{ label: "Quick Start", href: "/docs/start-here/", variant: "primary" }, { label: "CLI Reference", href: "/docs/cli-reference/", variant: "secondary" }, { label: "LLM Gateway", href: "/docs/gateway/", variant: "link" }] },
            featuresTitle: "Architecture", features: [
              { title: "Two Peer Data Planes", description: "Forward HTTP/MITM/WS capture (:23880) and 6-codec LLM/Decision gateway (:23881) over shared core infrastructure." },
              { title: "Agent-First Loop", description: "Record traffic, search req_* exchanges, scaffold YAML rules, replay, and verify with JSON-first commands." },
              { title: "Quality × Cache × Quota Routing", description: "Intelligent model/plan failover across OpenAI, Anthropic, and Gemini wire codecs with rolling usage tracking." },
              { title: "Zero-Leak Secrets & Safe Config", description: "Mode-0600 credentials in ~/.crabbro/secrets/ scrubbed before logging, plus atomic draft/validate/commit staging." },
            ], directoryTitle: "Documentation", markdown: "# Crabbro\n\nLocal HTTP/MITM proxy and multi-protocol LLM/Decision gateway for agents.\n\n[Quick Start](/docs/start-here/)\n",
          },
          items: docs.map((doc, index) => ({ ...doc, order: index + 1, description: `${doc.title} documentation for Crabbro.` })),
          labels: { navAriaLabel: "Main navigation", sidebarTitle: "Documentation", rawMarkdown: "Raw Markdown", previous: "Previous", next: "Next", paginationAriaLabel: "Adjacent documents", agentIndexes: [{ label: "llms.txt", href: "/llms.txt" }, { label: "agents.md", href: "/agents.md" }] },
          footer: { text: "crabbro.dev · MIT", links: [{ label: "Source on GitHub", href: "https://github.com/lidessen/crabbro", external: true }] },
        }],
      };
    },
  });
}

export default createSiteConfig();
