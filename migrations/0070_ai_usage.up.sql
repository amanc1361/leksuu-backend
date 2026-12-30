-- AI-coach usage ledger: one row per billable AI call (chat turn, writing
-- check, pronunciation score, voice minute). Drives per-user caps and the
-- admin usage report. Cost is estimated in micro-dollars so sub-cent calls
-- accumulate instead of rounding to zero.
CREATE TABLE ai_usage_events (
 id bigserial PRIMARY KEY,
 user_id text NOT NULL,
 feature text NOT NULL,
 provider text NOT NULL DEFAULT '',
 units int NOT NULL DEFAULT 1,
 est_cost_micro_usd bigint NOT NULL DEFAULT 0,
 created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ai_usage_events_user_feature_time ON ai_usage_events (user_id, feature, created_at);
CREATE INDEX ai_usage_events_time ON ai_usage_events (created_at);
