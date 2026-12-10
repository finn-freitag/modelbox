# Security

This document describes what modelbox protects, against whom, where the trust boundaries are, how secrets are
stored and how to report vulnerabilities. Implementation details: [ARCHITECTURE.md](ARCHITECTURE.md) §2, §6, §7, §11.

## Reporting a vulnerability

Please **do not open a public issue**. Use GitHub's private vulnerability reporting
(*Security → Report a vulnerability* in the `finn-freitag/modelbox` repository). Include the affected version
(`modelbox-dashboard version`, `modelbox-node -version`), a description, reproduction steps and the impact you expect.
You will get an acknowledgement within a few days; fixes are released as new image tags and announced in the release
notes. Only the latest release is supported with security fixes.

## Assets

- **Inference access** to the models (compute time, and the prompts / documents / audio users send).
- **Credentials**: user passwords, sessions, API keys, enrollment tokens, the private CA key, node keys.
- **Integrity of the nodes**: which model files run, and that nothing but the dashboard can drive them.
- **Management state** in PostgreSQL: users, roles, grants, deployments, audit log, usage.

## Threat model

| Actor | Assumed capabilities | Mitigations |
|---|---|---|
| Anonymous network attacker | Reaches the dashboard HTTP port and gRPC port 7443, maybe a node's port 7444 | No unauthenticated inference or management; login rate limiting (per IP and per account); gRPC requires a node certificate (or a valid single-use enrollment token for `Enroll`); node port 7444 accepts only the dashboard's client certificate; strict request size limits everywhere |
| Authenticated user / leaked API key | Valid key or session of a non-admin | Server-side authorization on every request (key scope ∩ owner's current grants, roles re-evaluated per request); keys can be scoped to models and surfaces, expire, be rate limited and revoked; options validated against schema and bounds (no `num_thread`/`num_ctx` beyond limits, no unknown options) |
| Malicious website in a user's browser | Can make the browser send requests | SameSite=Lax HttpOnly cookie, `X-Modelbox-CSRF` header + Origin check on every cookie-authenticated unsafe request, MCP Origin check, strict CSP (no inline script), API keys never in URLs |
| Malicious or compromised catalog source | Serves templates via `MODELBOX_CATALOG_URLS` | https only, strict validation, download hosts restricted to `registry.ollama.ai` / `huggingface.co`; whisper files require sha256, Ollama templates pin digests; the embedded catalog is the trusted baseline |
| Compromised node | Full control of one node host | It can see and alter traffic for models scheduled on it, but cannot impersonate the dashboard (CA key never leaves the dashboard), cannot reach other nodes, and is cut off immediately by revocation (checked on every connection and inference request) |
| Compromised model container (Ollama/whisper) | Code execution inside the driver container | Internal Docker networks only (Ollama gets egress for pulls), read-only rootfs, no capabilities, no Docker socket; the agent never proxies management endpoints |

Out of scope: an attacker with root on the dashboard host or access to its PostgreSQL / data volume, denial of service
by authenticated users beyond per-key rate limits, model output content (prompt injection against downstream tools is the
responsibility of the integrating application), side channels between models on the same GPU.

## Trust boundaries

```
 clients ──(1) HTTPS──▶ reverse proxy ──▶ dashboard ──(4)── PostgreSQL (internal network)
                                            ▲   │
                         (2) gRPC mTLS :7443│   │(3) HTTP/2 mTLS :7444
                                            │   ▼
                                           node agent ──(5)── Ollama / whisper.cpp (internal network)
```

1. **Clients → dashboard**: TLS terminated by your reverse proxy (`MODELBOX_PUBLIC_URL` https enables Secure cookies and
   HSTS). Authentication by session cookie (UI) or API key (APIs). `X-Forwarded-For` is honoured only from
   `MODELBOX_TRUSTED_PROXIES`.
2. **Node → dashboard (control)**: the node dials out. TLS 1.3; the node pins the CA fingerprint from its enrollment token
   and checks the dashboard identity (`urn:modelbox:dashboard`); the dashboard requires a node certificate issued by its CA
   whose serial is current (not revoked, renewal grace 10 minutes).
3. **Dashboard → node (inference)**: mutual TLS; the node accepts only `CN=dashboard` / `urn:modelbox:dashboard-client`
   from its CA, the dashboard verifies the expected node UUID. The node forwards only allowlisted inference paths, only
   for READY deployments named in `X-Modelbox-Deployment`, and checks that the request body targets that deployment's model.
   Credentials and `X-Modelbox-*` headers are stripped before forwarding.
4. **Dashboard → PostgreSQL**: internal Docker network, parameterized SQL only.
5. **Agent → drivers**: internal Docker network; model pull/delete/load are triggered only by the agent on control-plane
   commands, never by inference callers.

No component mounts the Docker socket. Containers run as non-root (uid 10001 for modelbox images), read-only, with all
capabilities dropped and `no-new-privileges`.

## How secrets are stored

| Secret | Where | Form |
|---|---|---|
| User passwords | PostgreSQL | argon2id (PHC string, per-password salt) |
| Session tokens (`mbx_session`, 256-bit random) | PostgreSQL | SHA-256 only; idle and absolute expiry |
| API keys (`mbx_` + 43 base62) | PostgreSQL | SHA-256 + 8-character display prefix; shown once at creation |
| Enrollment tokens (`mbx1.<CA fingerprint>.<secret>`) | PostgreSQL | SHA-256 of the secret; single use (atomic consumption), expiring |
| Bootstrap enrollment secret | `.env` of the all-in-one compose, and the full token in the internal `bootstrap` volume (0600, read-only for the node) | plaintext until used; useless after the node enrolled — remove it from `.env` afterwards |
| Private CA key | dashboard data volume, `/data/pki/ca-key.pem` | ECDSA P-256, file mode 0600 — **back it up, keep it private** |
| Dashboard server/client keys | memory (re-issued at start and daily) | ECDSA P-256 |
| Node key and certificate | node data volume, `/data/pki/` | ECDSA P-256, generated on the node (never sent), 0600 |
| PostgreSQL password | `.env` (0600) | plaintext, only in the compose environment |

Secret comparisons are constant-time where secrets are compared; secrets never appear in URLs or logs (the generated
first-admin password is printed once to the dashboard's stderr by design — change it at first login).

## Operational recommendations

- Put the dashboard behind HTTPS (Caddy profile in `deploy/dashboard`) and expose port 7443 only to node networks.
- Expose node port 7444 only to the dashboard host (firewall), even though it requires mTLS.
- Keep `allow_url_fetch` (MCP URL inputs) and custom models disabled unless needed.
- Give API keys the narrowest scope (surface + models), an expiry and a rate limit; revoke unused keys.
- Revoke a node (`Nodes → Revoke`) as soon as its host is suspected compromised; re-enroll with a token bound to its
  `node_id` after reinstalling.
- Watch the audit log (logins, key and deployment changes, node enrollment/revocation, settings).
- Update images regularly (Dependabot keeps pinned versions current; CI runs `govulncheck`).
