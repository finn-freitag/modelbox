# modelbox web UI

React 19 + Vite + TypeScript + TanStack Query. Built into `web/dist`, which the dashboard embeds.

```sh
npm ci
npm run dev:mock   # UI with an in-memory mock backend (no dashboard needed)
npm run dev        # proxies /api, /v1, /mcp to http://localhost:8080
npm run typecheck && npm run lint && npm test && npm run build
```

Requires Node >= 22.22 (react-router 8, vitest 5).

- API types: `src/api/types.ts`, hand-written from `docs/openapi.yaml` — keep them in sync.
- Mock backend: `src/api/mock/` (fixtures, option schema port in `schema.ts`, `specs.json` generated from
  `internal/catalog/options/specs.go`). Login with any password; the e-mail picks the role
  (`admin@…`, `installer@…`, anything else = user). It is excluded from production builds.
- Strict CSP: no inline scripts/styles, no external fonts or CDNs; dynamic widths are set via the CSSOM
  (React `style` props), which CSP `style-src 'self'` allows.
- Authorization in the UI (`useAuth().can(...)`, from `GET /api/v1/auth/me` permissions) only hides
  controls; the server enforces every permission.
