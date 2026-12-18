-- Functions generated from OpenAPI documents call third-party APIs directly (ADR-0039).
ALTER TABLE package_functions
    MODIFY transport ENUM('internal', 'http', 'grpc', 'rest') NOT NULL;
