# Desktop workbench development

From this directory, run `bun install --frozen-lockfile` and `bun run dev`.

- Normal preview: http://localhost:5173/
- Reference comparison: http://localhost:5173/?reference

The comparison loads the approved reference's request dataset together with
standalone preview bridge data (`src/preview-bridge.ts`) so every desktop
workspace (`Requests`, `Gateway`, `Offload`, `Rules`, `Daemon`, and
`Settings`) can be verified without a live daemon. In DEV `?reference` mode:

- No real MyGo RPC calls or credential/keychain reads or writes are executed.
- Mutations (such as gateway actions, rule toggles, and recording state) stay
  in-memory, and submitted secret/API key inputs are discarded without being
  saved or persisted.
- Production builds (`import.meta.env.DEV === false`) tree-shake
  `src/preview-bridge.ts` and all preview sample data out of the bundle.

The normal browser preview (and production builds without MyGo) continues to
show the authentic disconnected state when MyGo is unavailable.

Run `bun run typecheck`, `bun test`, and `bun run build` to verify and regenerate
the embedded assets. The reference dataset and preview bridge are imported only
in Vite development. Fonts use local installations and the system fallback.
