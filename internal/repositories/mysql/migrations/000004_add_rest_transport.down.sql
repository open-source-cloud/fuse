DELETE FROM package_functions WHERE transport = 'rest';
ALTER TABLE package_functions
    MODIFY transport ENUM('internal', 'http', 'grpc') NOT NULL;
