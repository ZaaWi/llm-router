ALTER TABLE ai_models DROP CONSTRAINT IF EXISTS ai_models_check,
 ADD COLUMN IF NOT EXISTS runtime text,
 ADD COLUMN IF NOT EXISTS upstream_model text,
 ADD COLUMN IF NOT EXISTS data_class text,
 ADD COLUMN IF NOT EXISTS timeout_sec integer NOT NULL DEFAULT 300 CHECK(timeout_sec BETWEEN 1 AND 900),
 ADD COLUMN IF NOT EXISTS daily_budget_usd numeric NOT NULL DEFAULT 0 CHECK(daily_budget_usd>=0),
 ADD COLUMN IF NOT EXISTS fallback_alias text REFERENCES ai_models(alias),
 ADD COLUMN IF NOT EXISTS enabled boolean NOT NULL DEFAULT true;

-- Legacy cloud names have no deployed upstream. Require an operator binding.
UPDATE ai_models SET runtime=provider, enabled=provider<>'litellm',
 data_class=CASE WHEN provider='ollama' THEN 'A' ELSE 'B' END,
 upstream_model=CASE provider WHEN 'ollama' THEN 'qwen2.5-coder:1.5b' WHEN 'opencode' THEN substr(alias,10) ELSE '' END,
 provider=CASE WHEN provider='litellm' THEN 'openrouter' ELSE provider END WHERE runtime IS NULL;
ALTER TABLE ai_models ALTER runtime SET NOT NULL, ALTER upstream_model SET NOT NULL, ALTER data_class SET NOT NULL;

ALTER TABLE ai_tasks DROP CONSTRAINT IF EXISTS ai_tasks_check,
 ADD COLUMN IF NOT EXISTS execution_mode text CHECK(execution_mode IN ('chat','agent')),
 ADD COLUMN IF NOT EXISTS context_sources jsonb NOT NULL DEFAULT '[]' CHECK(jsonb_typeof(context_sources)='array'),
 ADD COLUMN IF NOT EXISTS delivery text NOT NULL DEFAULT 'history' CHECK(delivery IN ('history','signal','both'));
UPDATE ai_tasks SET execution_mode=runner WHERE execution_mode IS NULL;
ALTER TABLE ai_tasks ALTER execution_mode SET NOT NULL;
CREATE OR REPLACE FUNCTION ai_check_local() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.class='A' AND (NEW.execution_mode<>'chat' OR NOT EXISTS
 (SELECT 1 FROM ai_models WHERE alias=NEW.model AND runtime='ollama' AND provider='ollama' AND data_class='A'))
 THEN RAISE EXCEPTION 'Class A requires local chat'; END IF;
 RETURN NEW;
END $$;
CREATE OR REPLACE TRIGGER ai_local BEFORE INSERT OR UPDATE OF model,class,execution_mode ON ai_tasks FOR EACH ROW EXECUTE FUNCTION ai_check_local();

ALTER TABLE ai_task_runs DROP CONSTRAINT IF EXISTS ai_task_runs_output_text_check,
 ADD CONSTRAINT ai_task_runs_output_text_check CHECK(octet_length(output_text)<=32768),
 DROP CONSTRAINT IF EXISTS ai_task_runs_error_text_check,
 ADD COLUMN IF NOT EXISTS requested_model text,
 ADD COLUMN IF NOT EXISTS fallback_triggered boolean NOT NULL DEFAULT false,
 ADD COLUMN IF NOT EXISTS fallback_reason text,
 ADD COLUMN IF NOT EXISTS context_sources_used jsonb NOT NULL DEFAULT '[]',
 ADD COLUMN IF NOT EXISTS tokens_in bigint,
 ADD COLUMN IF NOT EXISTS tokens_out bigint,
 ADD COLUMN IF NOT EXISTS provider text,
 ADD COLUMN IF NOT EXISTS initial_provider text;
CREATE TABLE IF NOT EXISTS ai_verified(provider text PRIMARY KEY, fingerprint text NOT NULL, verified_at timestamptz NOT NULL);

ALTER TABLE ai_models ADD COLUMN IF NOT EXISTS key_profile text NOT NULL DEFAULT '';
CREATE TABLE IF NOT EXISTS ai_shortlist(provider text NOT NULL, model text NOT NULL, PRIMARY KEY(provider,model));
ALTER TABLE ai_task_runs ADD COLUMN IF NOT EXISTS deleted_task_id bigint, ALTER COLUMN task_id DROP NOT NULL;
