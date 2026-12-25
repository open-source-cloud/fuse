-- A key with no scope left cannot do anything.
DELETE FROM api_keys WHERE id IN (SELECT api_key_id FROM api_key_scopes WHERE scope = 'worker');
DROP TABLE IF EXISTS api_key_packages;
ALTER TABLE api_key_scopes
    MODIFY scope ENUM('read', 'write', 'admin') NOT NULL;
DROP TABLE IF EXISTS worker_tasks;
DELETE FROM package_functions WHERE transport = 'pull';
ALTER TABLE package_functions
    MODIFY transport ENUM('internal', 'http', 'grpc', 'rest') NOT NULL;
