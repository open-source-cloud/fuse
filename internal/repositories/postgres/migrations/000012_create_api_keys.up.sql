-- ADR-0034: API keys for the HTTP API. Only the SHA-256 hash of a key is stored; the
-- plaintext is shown once, on creation.

CREATE TABLE api_keys (
    id           VARCHAR(32)  PRIMARY KEY,
    name         VARCHAR(256) NOT NULL,
    key_hash     CHAR(64)     NOT NULL,
    scopes       TEXT[]       NOT NULL DEFAULT '{}',
    created_at   TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    last_used_at TIMESTAMPTZ,
    expires_at   TIMESTAMPTZ,
    revoked_at   TIMESTAMPTZ
);
