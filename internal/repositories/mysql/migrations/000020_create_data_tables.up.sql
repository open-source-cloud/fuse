-- ADR-0087: tables of customer databases that may be queried through the API. Rows stay in those
-- databases; here is only where each table is. Mirrors PostgreSQL migration 000030.

CREATE TABLE data_tables (
    id           BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    name         VARCHAR(128)    NOT NULL,
    data_model   VARCHAR(150)    NOT NULL,
    driver       VARCHAR(20)     NOT NULL,
    credential   VARCHAR(255)    NOT NULL,
    secret       VARCHAR(255)    NOT NULL,
    environment  VARCHAR(255)    NOT NULL,
    table_name   VARCHAR(127)    NOT NULL,
    created_at   DATETIME(6)     NOT NULL,
    updated_at   DATETIME(6)     NOT NULL,

    CONSTRAINT uq_data_tables_name UNIQUE (name)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE data_table_keys (
    id             BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    data_table_id  BIGINT UNSIGNED NOT NULL,
    position       INT             NOT NULL,
    field          VARCHAR(255)    NOT NULL,

    CONSTRAINT uq_data_table_key UNIQUE (data_table_id, position),
    CONSTRAINT fk_data_table_key FOREIGN KEY (data_table_id)
        REFERENCES data_tables (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;
