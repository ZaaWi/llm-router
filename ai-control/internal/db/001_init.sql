CREATE TABLE IF NOT EXISTS ai_models (
 alias text PRIMARY KEY,
 provider text NOT NULL,
 CHECK ((alias IN ('local-private','local-fast') AND provider='ollama')
     OR (alias IN ('hybrid-general','hybrid-general--fallback') AND provider='litellm')
     OR (provider='opencode' AND alias LIKE 'opencode/%'))
);
INSERT INTO ai_models VALUES
 ('local-private','ollama'),('local-fast','ollama'),
 ('hybrid-general','litellm'),('hybrid-general--fallback','litellm')
ON CONFLICT DO NOTHING;

CREATE TABLE IF NOT EXISTS ai_tasks (
 id bigserial PRIMARY KEY,
 name text NOT NULL,
 class text NOT NULL CHECK(class IN ('A','B','C')),
 model text NOT NULL REFERENCES ai_models(alias),
 runner text NOT NULL CHECK(runner IN ('chat','agent')),
 prompt text NOT NULL,
 cron text NOT NULL DEFAULT '',
 event text NOT NULL DEFAULT '',
 timeout_seconds integer NOT NULL CHECK(timeout_seconds BETWEEN 1 AND 900),
 enabled boolean NOT NULL DEFAULT true,
 CHECK(class <> 'A' OR (runner='chat' AND model IN ('local-private','local-fast'))),
 CHECK(model NOT LIKE 'opencode/%' OR runner='agent')
);
CREATE INDEX IF NOT EXISTS ai_tasks_event ON ai_tasks(event) WHERE enabled;

CREATE TABLE IF NOT EXISTS ai_task_runs (
 id bigserial PRIMARY KEY,
 task_id bigint NOT NULL REFERENCES ai_tasks(id),
 trigger_type text NOT NULL CHECK(trigger_type IN ('manual','cron','event')),
 scheduled_at timestamptz,
 created_at timestamptz NOT NULL DEFAULT now(),
 started_at timestamptz,
 finished_at timestamptz,
 status text NOT NULL DEFAULT 'queued' CHECK(status IN
 ('queued','running','succeeded','failed','cancelled','timed_out','interrupted')),
 UNIQUE(task_id,scheduled_at)
);
CREATE INDEX IF NOT EXISTS ai_runs_pending ON ai_task_runs(id) WHERE status='queued';
