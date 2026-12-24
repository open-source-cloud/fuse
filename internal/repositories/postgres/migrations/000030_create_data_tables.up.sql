-- ADR-0087: tables of customer databases that may be queried through the API. Rows stay in those
-- databases; here is only where each table is.

CREATE TABLE data_tables (
    id           BIGSERIAL     PRIMARY KEY,
    name         VARCHAR(128)  NOT NULL UNIQUE,
    data_model   VARCHAR(150)  NOT NULL,
    driver       VARCHAR(20)   NOT NULL,
    credential   VARCHAR(255)  NOT NULL,
    secret       VARCHAR(255)  NOT NULL,
    environment  VARCHAR(255)  NOT NULL,
    table_name   VARCHAR(127)  NOT NULL,
    created_at   TIMESTAMPTZ   NOT NULL,
    updated_at   TIMESTAMPTZ   NOT NULL
);

CREATE TABLE data_table_keys (
    id             BIGSERIAL     PRIMARY KEY,
    data_table_id  BIGINT        NOT NULL REFERENCES data_tables (id) ON DELETE CASCADE,
    position       INT           NOT NULL,
    field          VARCHAR(255)  NOT NULL,

    CONSTRAINT uq_data_table_key UNIQUE (data_table_id, position)
);
