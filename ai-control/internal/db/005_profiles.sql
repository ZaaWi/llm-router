CREATE TABLE IF NOT EXISTS ai_mcp_profiles (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 name text NOT NULL UNIQUE,
 description text NOT NULL,
 allowed_tools jsonb NOT NULL CHECK (jsonb_typeof(allowed_tools) = 'array'),
 max_pod_log_lines int NOT NULL CHECK (max_pod_log_lines BETWEEN 0 AND 100),
 system_instructions text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS ai_context_profiles (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 name text NOT NULL UNIQUE,
 description text NOT NULL,
 sources jsonb NOT NULL CHECK (jsonb_typeof(sources) = 'array'),
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now()
);

ALTER TABLE ai_tasks
 ADD COLUMN IF NOT EXISTS mcp_profile_id bigint REFERENCES ai_mcp_profiles(id),
 ADD COLUMN IF NOT EXISTS context_profile_id bigint REFERENCES ai_context_profiles(id);
CREATE INDEX IF NOT EXISTS ai_tasks_mcp_profile ON ai_tasks(mcp_profile_id);
CREATE INDEX IF NOT EXISTS ai_tasks_context_profile ON ai_tasks(context_profile_id);

ALTER TABLE ai_task_runs
 ADD COLUMN IF NOT EXISTS mcp_profile_name text,
 ADD COLUMN IF NOT EXISTS mcp_tools_used jsonb NOT NULL DEFAULT '[]'::jsonb;

INSERT INTO ai_mcp_profiles(name,description,allowed_tools,max_pod_log_lines) VALUES
 ('observability','Cluster health, watchdog alerts and bounded pod logs',
  '["get_cluster_summary","get_cluster_overview","get_watchdog_alerts","get_pod_logs"]',50),
 ('network_sensors','Router and environmental telemetry',
  '["get_cudy_status","get_sensors"]',0),
 ('full_readonly','All read-only telemetry tools',
  '["get_cluster_summary","get_cluster_overview","get_watchdog_alerts","get_pod_logs","get_cudy_status","get_sensors"]',100);

-- Existing Class B agents historically had the full read-only tool set.
UPDATE ai_tasks SET mcp_profile_id=(SELECT id FROM ai_mcp_profiles WHERE name='full_readonly')
 WHERE execution_mode='agent' AND class='B';
