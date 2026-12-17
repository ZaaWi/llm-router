ALTER TABLE ai_task_runs
 ADD COLUMN IF NOT EXISTS output_text text CHECK (octet_length(output_text) <= 16384),
 ADD COLUMN IF NOT EXISTS error_text text CHECK (octet_length(error_text) <= 512),
 ADD COLUMN IF NOT EXISTS duration_ms bigint,
 ADD COLUMN IF NOT EXISTS model_used text;
