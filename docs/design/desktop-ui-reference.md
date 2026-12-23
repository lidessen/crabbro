# Desktop UI reference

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
