ALTER TABLE ai_usage_events
 DROP COLUMN IF EXISTS total_tokens,
 DROP COLUMN IF EXISTS completion_tokens,
 DROP COLUMN IF EXISTS prompt_tokens,
 DROP COLUMN IF EXISTS model;
