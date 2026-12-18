-- ADR-0034: API keys for the HTTP API. Only the SHA-256 hash of a key is stored; the
-- plaintext is shown once, on creation. Mirrors PostgreSQL migration 000012, with the
-- scopes array in the api_key_scopes child table.

CREATE TABLE api_keys (
    id           VARCHAR(32)  NOT NULL PRIMARY KEY,
    name         VARCHAR(256) NOT NULL,
    key_hash     CHAR(64)     NOT NULL,
    created_at   DATETIME(6)  NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    last_used_at DATETIME(6),
    expires_at   DATETIME(6),
    revoked_at   DATETIME(6)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

-- Scopes of a key (PostgreSQL stores them as TEXT[]). A key holds each scope at most once;
-- the ENUM order is the scope rank, so reads ordered by scope return read, write, admin.
CREATE TABLE api_key_scopes (
    api_key_id  VARCHAR(32)                     NOT NULL,
    scope       ENUM('read', 'write', 'admin')  NOT NULL,

    PRIMARY KEY (api_key_id, scope),
    CONSTRAINT fk_api_key_scope FOREIGN KEY (api_key_id)
        REFERENCES api_keys (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;
