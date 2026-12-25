UPDATE node_heartbeats SET port = 0 WHERE port > 32767;
ALTER TABLE node_heartbeats ALTER COLUMN port TYPE SMALLINT;
