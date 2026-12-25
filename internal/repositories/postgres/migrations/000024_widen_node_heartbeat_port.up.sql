-- SMALLINT stops at 32767, and a port goes up to 65535.
ALTER TABLE node_heartbeats ALTER COLUMN port TYPE INTEGER;
