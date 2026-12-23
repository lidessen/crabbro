# Desktop workbench development

From this directory, run `bun install --frozen-lockfile` and `bun run dev`.

- Normal preview: http://localhost:5173/
- Reference comparison: http://localhost:5173/?reference

The comparison loads the approved reference's request dataset into the same
workbench. The recording switch is simulated locally in reference mode. The
normal browser preview shows the disconnected state when MyGo is unavailable.

Run `bun run typecheck`, `bun test`, and `bun run build` to verify and regenerate
the embedded assets. The reference dataset is imported only in Vite development.
Fonts use local installations and the system fallback.
