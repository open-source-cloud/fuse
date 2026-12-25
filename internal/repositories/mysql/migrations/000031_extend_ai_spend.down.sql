DROP TABLE IF EXISTS ai_daily_metadata_spend;
ALTER TABLE ai_daily_spend DROP COLUMN unpriced_calls;
ALTER TABLE ai_run_spend DROP COLUMN unpriced_calls;
