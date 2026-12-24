-- ADR-0060: data models. Each version is one JSON Schema document, kept in the object store under
-- definition_ref. The latest version is the highest number. Mirrors PostgreSQL migration 000020.

CREATE TABLE data_models (
    id          BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    model_id    VARCHAR(128)    NOT NULL,
    created_at  DATETIME(6)     NOT NULL DEFAULT CURRENT_TIMESTAMP(6),

    CONSTRAINT uq_data_models_model_id UNIQUE (model_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE data_model_versions (
    id              BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    data_model_id   BIGINT UNSIGNED NOT NULL,
    version         INT             NOT NULL,
    title           VARCHAR(500)    NOT NULL,
    description     VARCHAR(500)    NOT NULL,
    definition_ref  VARCHAR(512)    NOT NULL,
    created_at      DATETIME(6)     NOT NULL,

    CONSTRAINT uq_data_model_version UNIQUE (data_model_id, version),
    CONSTRAINT fk_data_model_version FOREIGN KEY (data_model_id)
        REFERENCES data_models (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;
