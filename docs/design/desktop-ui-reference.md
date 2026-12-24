# Desktop UI reference

## Desktop navigation and design acceptance criteria

### Intentional departures from the original design

- Restore the colorful native crab icon and the original Lucide icons. Keep the
  macOS traffic lights clear of the toolbar controls.
- Keep six top-level destinations visible across pages in this order — Requests,
  Gateway, Offload, Rules, Daemon, Settings. Put request search inside the list.
- Use the same compact spacing and typography across all pages in both
  Porcelain (Light) and Night Sail (Dark).

### Page previews and requirements

With `bun run dev` running in `web/`, append each suffix to the Vite address
(by default `http://localhost:5173/`). The `?reference` query loads sample data.
Remove just `?reference` and keep the hash to review the disconnected browser
preview. The criteria below are design requirements, not test results.

| Page | Dev preview suffix | Primary task | Design acceptance criteria |
| --- | --- | --- | --- |
| Requests | `?reference#requests` | Search and filter traffic, then inspect a request. | Use Up/Down and Home/End in the list. The selected row, timeline and inspector must agree. Keep credentials hidden in evidence. |
| Gateway — Overview | `?reference#gateway/overview` | Check gateway health and identify plans or routes needing attention. | Distinguish a stopped listener from an offline daemon. Mark each stale summary when a refresh fails. |
| Gateway — Plans & Quotas | `?reference#gateway/plans` | Compare remaining quota and reset timing across plans. | Keep plan configuration read-only. Show remaining percentage and reset time per window when available. Distinguish stale or missing data from zero quota. |
| Gateway — Routes | `?reference#gateway/routes` | Expand a route to inspect multi-tier targets. | Keep each plan/model pair, priority and enabled state together so the order of tiers is clear. |
| Gateway — Usage | `?reference#gateway/usage` | Compare usage across 1h, 24h and 7d time windows. | Label the reported window and show requests, errors and tokens in a per-model breakdown by plan. Keep stale results tied to their original window. |
| Offload | `?reference#offload` | Trace a proxy match to its gateway target and last captured hit. | Label plan-managed rules as read-only. Offer enable and disable controls only for independently managed rules. |
| Rules | `?reference#rules` | Review match scope and priority, then toggle eligible rules. | Make read-only rules identifiable and prevent changes while offline. Keep each action aligned with its rule. |
| Daemon | `?reference#daemon` | Check proxy and gateway listeners, the control socket and MITM certificate trust. | Show connection status alongside listener addresses. Distinguish trusted and unverified certificates. Keep Refresh reachable offline. |
| Settings | `?reference#settings` | Review credential metadata and manage stored keys. | List names, update times, and non-secret Gateway plan references only; never display credential values. Open the form on demand, mask the key during entry and require confirmation before deletion. |

Review every page in both themes at 1024 × 664 and 736 × 664. At narrow
widths, keep navigation, details and actions reachable without clipping.
Tab through controls and check that keyboard focus stays visible and the
active page and Gateway tab remain identifiable.

## Historical traffic inspector

Open [desktop-ui-reference.html](desktop-ui-reference.html) directly in a browser.
The self-contained traffic inspector uses sample requests and demonstrates the
desktop layout and interaction states.

## Provenance

The upstream original design had SHA-256
`76beb9b884ffbbe8754cf16462d8d2fb99546aac80ba89b031a5a61b5f16c8b6`.
It was imported into the repository with only the remote font import replaced
by local font reading. This update adds the thin standalone HTML document shell
and a zero-margin, zero-padding base reset, moving the existing stylesheet
into the document head. The original CSS, markup, icons, sample data and
interaction code are preserved.

## Visual specification

- The reference is 1024 × 664 CSS pixels. A 50px toolbar sits above a 78px
  two-lane request timeline. The remaining area is a split traffic list and
  request inspector with independent scrolling.
- The toolbar contains the crab mark, recording switch, font selector and
  light/dark appearance controls. The timeline marks Proxy (:23880) and
  Gateway (:23881) requests, with a highlighted selection and linked marks
  for offload traffic.
- The left pane presents source filters, compact 48px request rows, request
  method and path, client, source, latency and outcome, and a footer with
  keyboard hints and source ports.
- The right pane shows the selected request title, ID, client, time and final
  verdict, followed by total latency, a proportional timing waterfall,
  execution timeline, sanitized evidence and a collapsible Ask agent draft.
- The palette uses neutral surfaces, subtle borders and rounded selection
  backgrounds, with indigo selection and red error accents. System typography
  is the default, with monospaced identifiers, timestamps and status codes.
  Inter and Geist are available when the respective local font can load.
- At 736px the existing compact breakpoints retain the split layout with a
  325px list, reduced spacing, hidden row icons and a compact detail timeline.
  Below 701px the existing layout stacks the panes.

## Side-by-side acceptance checklist

Open the reference beside the implementation using the same viewport, font
and appearance. Check each row against the reference behavior.

| Check | Reference acceptance criteria |
| --- | --- |
| [ ] Desktop, 1024 × 664 | Toolbar and dual-lane timeline span the window. List and inspector sit side by side with no page overflow. The initial request is Claude Code POST /v1/messages, Recovered 200, 1.24 s. |
| [ ] Narrow, 736 × 664 | Both panes and all source controls remain usable. Compact spacing and hidden row icons match the reference. Scroll the list and inspector to reach their contents. |
| [ ] Local/offline | Open the HTML via `file://` with network access disabled. Icons, styling, sample data and controls load without remote requests or a server. |
| [ ] Source filters | All traffic shows the complete sample set. Proxy and Gateway each include offload traffic, and Offload shows only the shared path. Active filter, list and timeline agree. Selection stays valid when changing filters. |
| [ ] Selection | Clicking a row or timeline mark updates the highlighted row, selected time, verdict, waterfall, execution timeline, evidence and draft together. Arrow Up/Down and Home/End navigate the visible rows. |
| [ ] Outcomes | Compare recovered failover, direct success and failed requests. The initial waterfall shows Anthropic 429 (180 ms), then Bedrock 200 (1.06 s). Error details and sanitized evidence reflect the selected request. |
| [ ] Recording | Toggle Recording to Paused and back. Switch state and capture status change while retained sample requests stay available. |
| [ ] Appearance and font | Initial appearance follows the system preference. Light and Dark buttons update the palette and pressed state. System is always available. Inter and Geist are enabled only when local font loading succeeds. |
| [ ] Ask agent | Expand and collapse the read-only investigation draft. Changing selection regenerates the draft. Copy reports success or selects the draft for manual copying if clipboard access is unavailable. |
| [ ] Keyboard and motion | Keyboard focus remains visible, selected rows expose their selection state, and toggles expose their state. Reduced-motion preference suppresses the reference animations. |

The reference is a UI fixture. Its recording switch, evidence and investigation
draft operate on the embedded sample data.
