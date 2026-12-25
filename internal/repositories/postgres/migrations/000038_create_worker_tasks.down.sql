DELETE FROM api_keys WHERE 'worker' = ANY (scopes);
DROP TABLE IF EXISTS api_key_packages;
DROP TABLE IF EXISTS worker_tasks;
-- PostgreSQL cannot remove a value from an enum, so transport_type keeps 'pull'.
DELETE FROM package_functions WHERE transport = 'pull';
