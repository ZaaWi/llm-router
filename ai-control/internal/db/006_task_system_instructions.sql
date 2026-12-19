DO $$
BEGIN
 IF NOT EXISTS (
  SELECT FROM pg_attribute
  WHERE attrelid = 'ai_tasks'::regclass AND attname = 'system_instructions' AND NOT attisdropped
 ) THEN
  ALTER TABLE ai_tasks ADD COLUMN IF NOT EXISTS system_instructions text NOT NULL DEFAULT '';
  UPDATE ai_tasks AS t SET system_instructions = p.system_instructions
  FROM ai_mcp_profiles AS p
  WHERE t.mcp_profile_id = p.id AND t.system_instructions = '' AND p.system_instructions <> '';
 END IF;
END
$$;
