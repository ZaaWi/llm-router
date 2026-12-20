ALTER TABLE ai_task_runs ADD COLUMN IF NOT EXISTS execution_mode text;

UPDATE ai_task_runs
SET execution_mode = CASE WHEN opencode_session_id IS NOT NULL AND opencode_session_id <> '' THEN 'agent' ELSE 'chat' END
WHERE execution_mode IS NULL;
