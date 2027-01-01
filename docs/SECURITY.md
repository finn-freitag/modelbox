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
| Anonymous network attacker | Reaches the dashboard HTTP port and gRPC port 7443, maybe a node's port 7444 | No unauthenticated inference or management; login rate limiting (per client – IPv6 per /64 – and per account, bounded tables that cannot be flushed); body read deadlines against slow-body attacks; gRPC requires a node certificate (or a valid single-use enrollment token for `Enroll`); node port 7444 accepts only the dashboard's client certificate; strict request size limits everywhere |
| Authenticated user / leaked API key | Valid key or session of a non-admin | Server-side authorization on every request (key scope ∩ owner's current grants, roles re-evaluated per request, event streams re-validated); keys can be scoped to models and surfaces, expire, be rate limited and revoked; default rate (120/min) and concurrency (4) limits per key; options validated against schema and bounds; deployment-level options (context size, GPU/CPU/batch settings, keep-alive) cannot be changed per request unless the deployment allows it; plain users see no node topology, creators or other users' grants |
| Leaked admin API key (scope `manage`) | Management API as the admin | Cannot create users, change roles, set passwords, re-enable users, change settings, create keys or enrollment tokens (interactive session required; so no rogue node can be enrolled with it), so it cannot be turned into a persistent interactive account; revoke the key to end all access including its event streams |
| Malicious website in a user's browser | Can make the browser send requests | SameSite=Lax HttpOnly cookie, `X-Modelbox-CSRF` header + Origin check on every cookie-authenticated unsafe request, MCP Origin check, strict CSP (no inline script), API keys never in URLs |
| Malicious or compromised catalog source | Serves templates via `MODELBOX_CATALOG_URLS` | https only, strict validation, download hosts restricted to `registry.ollama.ai` / `huggingface.co`; whisper and image model files require sha256 (image models only as GGUF or safetensors, which cannot carry code), Ollama templates pin digests; the embedded catalog is the trusted baseline |
| Compromised node | Full control of one node host | It can see and alter traffic for models scheduled on it, but cannot impersonate the dashboard (CA key never leaves the dashboard), cannot reach other nodes, and is cut off by revocation (checked on every connection, every 30 s on a live control stream and on every inference request). Its reports are bounded and rate limited, it cannot change its enrolled inference address or renew its certificate outside the renewal window |
| Compromised model container (Ollama, whisper, stable-diffusion.cpp, rembg) | Code execution inside the driver container | Internal Docker networks only (Ollama gets egress for pulls), read-only rootfs, no capabilities, no Docker socket; the agent never proxies management endpoints |

Out of scope: an attacker with root on the dashboard host or access to its PostgreSQL / data volume, denial of service
by authenticated users beyond the rate, concurrency and option limits described below, model output content (prompt injection against downstream tools is the
responsibility of the integrating application), side channels between models on the same GPU.

## Trust boundaries

```
 clients ──(1) HTTPS──▶ reverse proxy ──▶ dashboard ──(4)── PostgreSQL (internal network)
                                            ▲   │
                         (2) gRPC mTLS :7443│   │(3) HTTP/2 mTLS :7444
                                            │   ▼
                                           node agent ──(5)── Ollama / whisper.cpp / stable-diffusion.cpp / rembg (internal network)
```

1. **Clients → dashboard**: TLS terminated by your reverse proxy (`MODELBOX_PUBLIC_URL` https enables Secure cookies and
   HSTS). Authentication by session cookie (UI) or API key (APIs). `X-Forwarded-For` is honoured only from
   `MODELBOX_TRUSTED_PROXIES` – trust only the proxy's own address (the compose files give Caddy the fixed address
   `172.30.81.10` and trust exactly that; a whole Docker subnet would include the bridge gateway that forwards
   published ports, letting anyone spoof client IPs). The plain-HTTP port 8080 is published on `127.0.0.1` only by
   default (all-in-one quickstart and `deploy/dashboard`).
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
| Bootstrap admin password (`MODELBOX_ADMIN_PASSWORD`) | `.env` / container environment | plaintext until removed; must be changed at first login by default, then useless |
| Bootstrap enrollment secret | `.env` of the all-in-one compose, and the full token in the internal `bootstrap` volume (0600, read-only for the node) | plaintext until used; useless after the node enrolled — remove it from `.env` afterwards |
| Private CA key | dashboard data volume, `/data/pki/ca-key.pem` | ECDSA P-256, file mode 0600 — **back it up, keep it private** |
| Dashboard server/client keys | memory (re-issued at start and daily) | ECDSA P-256 |
| Node key and certificate | node data volume, `/data/pki/` | ECDSA P-256, generated on the node (never sent), 0600 |
| PostgreSQL password | `.env` (0600) | plaintext, only in the compose environment |

Secret comparisons are constant-time where secrets are compared; secrets never appear in URLs or logs (the generated
first-admin password is printed once to the dashboard's stderr by design — change it at first login).

## Hardening details (as built)

**Revocation everywhere.** Sessions and API keys are re-validated on every request. The SSE stream
`/api/v1/events` re-validates its credential on every keep-alive (15 s) and uses the fresh role for visibility;
logout, password change/reset, role change, disabling/deleting a user and deleting a key close the affected
streams immediately. At most 8 streams per user. A revoked node loses its control stream right away (and at the
latest at the next 30 s ping, also when revoked while connecting).

**Passwords and sessions.** Changing the own password ends all other sessions of the user and keeps the current
session and the user's API keys (the user proved knowledge of the old password; revoke keys separately if they
may have leaked). An admin password reset ends all sessions **and deletes all API keys** of that user and forces a
new password at the next login. The bootstrap admin must change the initial password at first login, also when
it came from `MODELBOX_ADMIN_PASSWORD` (`MODELBOX_ADMIN_PASSWORD_MUST_CHANGE=false` for automation); remove that
variable after the first start.

**Session-only administration.** API keys – including admin keys with scope `manage` – cannot create users,
change roles, set passwords, re-enable users, change settings, create API keys, create enrollment tokens (new
nodes and re-enrollment) or change passwords. These actions need an interactive session (re-entering the password
is not required). Keys can still read state, manage deployments and nodes, disable users and delete keys, so treat
manage keys as admin credentials anyway (expiry, narrow use, revoke when unused).

**Deployment-level options.** Per-request options are bounded by schema ∩ template ∩ deployment limits ∩ node
ceilings. Options that affect all users of a deployment – load-time options (`num_ctx`, `num_batch`, `num_gpu`,
`main_gpu`, `num_thread`, `use_mmap`; a change reloads the model) and `keep_alive` – cannot be changed per request
(only their effective value is accepted) unless the deployment limits mark them `adjustable`; then min/max
apply, an adjustable `num_ctx` is capped by a node-derived ceiling ((node memory − model size) / 128 KiB per
token) and `keep_alive` is never negative and at most 24 h unless the deployment sets an explicit max. Only installers/admins configure deployments; catalogs cannot make
options adjustable. Residual risk: callers can still choose expensive but bounded request options
(`num_predict`, large prompts, JSON-schema `format` up to 64 KiB) – set limits on deployments used by many people.

**Resource limits.** Default 120 requests/minute and 4 concurrent inference requests per API key (web sessions:
per user) and 8 concurrent requests per user across all keys and sessions, admin-configurable
(`default_rate_limit_per_minute`, `default_concurrency_per_key`, `max_concurrency_per_user`). Non-admins may give
their keys rate limits (general and per model, each counted separately) only up to the default, and own at most 20 keys (`max_api_keys_per_user`). JSON inference bodies are capped at 16 MiB (`MODELBOX_MAX_INFERENCE_BODY_BYTES`) and binary inputs at
10 MiB by default; bodies are decoded in memory, so size the dashboard's memory limit for the expected
concurrency. Request bodies must arrive within 30 s (login, management), 2 min (JSON inference, MCP) or
10 min (uploads). A 30 s default deadline is set for every request body before routing, so requests rejected
early (401/403/404/405/CSRF, MCP authentication) cannot hold a connection by trickling their body; there is no
global read timeout because responses stream. Limit connections per client at the
reverse proxy. Existing installations keep their saved settings: review the rate/concurrency limits after an
upgrade (a previously saved `0` means unlimited).

**Node control plane.** Node reports are bounded (≤ 16 GPUs, non-negative byte counts ≤ 1 PiB, string lengths,
1 MiB per message) and rate limited (20 messages/s, burst 200; exceeding it drops the stream). Control stream
connects are limited per node id (1/s, burst 5), checked from the certificate before any database work.
`Hello.last_revision` is followed in one statement and ignored when implausible. The inference address
(`advertise_url`) is validated like at enrollment and cannot be changed by a Hello: moving a node requires
re-enrollment with a token bound to its `node_id`. Certificates are renewed only within 30 days of expiry and at
most hourly, so a stolen node certificate cannot be used to mint fresh certificates at will.

**Known limitations / residual risks.**
- *OCR fixed prompt is not a security boundary*: OCR models are also usable on `/chat` with any prompt; the fixed
  prompt only makes the OCR endpoint work out of the box.
- *Compromised node attracts deployments*: a node can report inflated hardware so the scheduler places new
  deployments (and thus prompts) on it. New nodes are schedulable right after enrollment; protect enrollment
  tokens, review new nodes in the audit log and pin sensitive deployments to trusted nodes (`node_id`).
- *Remote catalogs* (`MODELBOX_CATALOG_URLS`) are trusted like the embedded catalog and may override built-in
  template ids; only use sources you control (https, validated, but not signed).
- *Custom models* (off by default) without a digest are not integrity-pinned; a malicious GGUF file could target
  parser bugs in Ollama, whisper.cpp, stable-diffusion.cpp and rembg, which run read-only without capabilities on an internal network.
- Rate limits, login limits and SSE state are per dashboard process (single instance).

## Operational recommendations

- Put the dashboard behind HTTPS (Caddy profile in `deploy/dashboard`) and expose port 7443 only to node networks.
  The all-in-one quickstart serves plain HTTP on `127.0.0.1:8080`: fine for a browser on the same host, never
  publish it to a network (cookies would not be `Secure`, keys and passwords travel in clear text).
- Set `MODELBOX_TRUSTED_PROXIES` to exactly your reverse proxy's address (the dashboard warns about wider ranges).
- Expose node port 7444 only to the dashboard host (firewall), even though it requires mTLS.
- Keep `allow_url_fetch` (MCP URL inputs) and custom models disabled (the defaults) unless needed.
- Give API keys the narrowest scope (surface + models), an expiry and a rate limit; revoke unused keys. Mark
  deployment-level options adjustable only where callers really need them, with a tight `max`.
- Revoke a node (`Nodes → Revoke`) as soon as its host is suspected compromised; re-enroll with a token bound to its
  `node_id` after reinstalling.
- Watch the audit log (logins, key and deployment changes, node enrollment/revocation, settings).
- Update images regularly (third-party images are pinned by digest and Dependabot keeps them current; CI runs
  `govulncheck`). `latest` (and its alias `edge`) follows the main branch.
