-- ADR-0060: data models. Each version is one JSON Schema document, kept in the object store under
-- definition_ref. The latest version is the highest number.

CREATE TABLE data_models (
    id          BIGSERIAL     PRIMARY KEY,
    model_id    VARCHAR(128)  NOT NULL UNIQUE,
    created_at  TIMESTAMPTZ   NOT NULL DEFAULT NOW()
);

CREATE TABLE data_model_versions (
    id              BIGSERIAL     PRIMARY KEY,
    data_model_id   BIGINT        NOT NULL REFERENCES data_models (id) ON DELETE CASCADE,
    version         INT           NOT NULL,
    title           VARCHAR(500)  NOT NULL,
    description     VARCHAR(500)  NOT NULL,
    definition_ref  VARCHAR(512)  NOT NULL,
    created_at      TIMESTAMPTZ   NOT NULL,

    CONSTRAINT uq_data_model_version UNIQUE (data_model_id, version)
);
