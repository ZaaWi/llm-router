ALTER TABLE ai_task_runs
 ADD COLUMN IF NOT EXISTS opencode_session_id text,
 ADD COLUMN IF NOT EXISTS opencode_last_event jsonb;

CREATE TABLE IF NOT EXISTS ai_opencode_models (model text PRIMARY KEY);
