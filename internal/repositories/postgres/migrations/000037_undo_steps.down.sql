-- PostgreSQL cannot drop a value from an enum type. The extra journal values stay and are harmless.
DROP TABLE execution_trace_undos;
