-- PostgreSQL cannot drop a value from an enum type. Packages with rest functions must be
-- deleted before rolling back further; the value itself stays and is harmless.
SELECT 1;
