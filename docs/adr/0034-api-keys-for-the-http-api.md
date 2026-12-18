# 0034. API keys for the HTTP API

- Status: Accepted
- Date: 2026-12-15
- Deciders: Gustavo Bertoi, Daniel Alves

## Context and Problem Statement

The HTTP API had no authentication. Public environments relied on platform basic auth,
which cannot tell callers apart, cannot be scoped, and cannot be rotated without downtime.
Other systems, including hosted products built on FUSE, need to drive the engine through
its API ([#104](https://github.com/open-source-cloud/fuse/issues/104)). The same keys will
authenticate the MCP endpoint.

## Decision Drivers

- Callers are services, not people: no login flow, no sessions.
- A leaked database dump must not leak usable keys.
- Rotation without downtime, revocation that takes effect on the next request.
- Local development stays frictionless.
- No new infrastructure (no identity provider) for the first cut.

## Considered Options

- Opaque random keys stored as a SHA-256 hash in Postgres
- Signed tokens (JWT) with a shared signing key
- Keep platform basic auth and add an allow-list of client IPs

## Decision Outcome

Chosen option: **opaque random keys stored hashed**, because they meet every driver with the
least moving parts and can be revoked immediately.

- Format: `fuse_<id>_<secret>`. `<id>` is 12 hex characters used to look the key up;
  `<secret>` is 32 random bytes, base64url. The `fuse_` prefix makes leaked keys easy to
  spot in logs and secret scanners.
- Storage: table `api_keys` (migration 000012) with the SHA-256 hash of the whole key,
  name, scopes, `created_at`, `last_used_at`, `expires_at`, `revoked_at`. The plaintext is
  returned once on creation. A fast hash is enough because keys carry 256 bits of entropy.
  Comparison is constant time.
- Transport: `Authorization: Bearer <key>` on every `/v1` route. `/health`, `/healthz`,
  `/readyz`, `/metrics` and `/docs` stay open. `/v1/hooks/*` stays open because webhooks
  verify their own HMAC signature and their senders cannot add a bearer token. CORS
  preflight (`OPTIONS`) stays open.
- Scopes: `read` (GET, HEAD), `write` (everything else; implies read), `admin` (managing
  keys under `/v1/api-keys`; implies write). Missing or invalid key: 401 with
  `WWW-Authenticate: Bearer`. Valid key without the scope: 403.
- Switch: `API_AUTH_ENABLED`, off by default for local development. The server logs a
  warning when it is off.
- Bootstrap: `fuse api-keys create|list|revoke` against Postgres, or an optional static
  admin key in `API_AUTH_ADMIN_KEY` (at least 32 characters) for platforms where running a
  CLI is awkward. The static key should be removed once stored keys exist.
- `last_used_at` is written at most once a minute per key.

### Consequences

- Good: keys can be issued per caller, scoped, expired and revoked; rotation is "create
  new, switch caller, revoke old".
- Good: the same middleware protects the MCP endpoint when it lands.
- Bad: each authenticated request reads one row by primary key. Acceptable at current
  volumes; a short in-process cache can be added if it shows up in profiles.
- Neutral: keys are global to the engine. Per-tenant or per-environment keys can be
  added later with a column, without changing the key format.

## Pros and Cons of the Options

### Signed tokens (JWT)

- Good: no database read per request.
- Bad: revocation needs a deny list, which brings the database read back; a leaked
  signing key forges every token.

### Basic auth plus IP allow-list

- Good: nothing to build.
- Bad: one shared credential, no scopes, rotation needs a redeploy, IPs are not stable on
  managed platforms.

## More Information

- Code: `internal/auth/apikey.go`, `internal/services/apikey_service.go`,
  `internal/handlers/api_auth.go` (middleware), `internal/handlers/api_keys.go`,
  `internal/handlers/api_key.go`, `internal/repositories/postgres/apikey.go`,
  `internal/app/cli/apikeys.go`. Config: `APIAuthConfig` in `internal/app/config/config.go`.
- Related: [ADR-0031](0031-settings-secrets-and-environments.md) (secrets and environments).
