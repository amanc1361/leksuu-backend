-- Real provider token usage on the AI ledger (migration 0070): settlement
-- rows (units = 0) record the answering model and the token counts from the
-- provider response's usage block, with est_cost_micro_usd carrying the
-- delta vs the pre-call flat estimate. Rows written before this migration
-- (and providers that report no usage) keep zero token counts.
ALTER TABLE ai_usage_events
 ADD COLUMN model text NOT NULL DEFAULT '',
 ADD COLUMN prompt_tokens int NOT NULL DEFAULT 0,
 ADD COLUMN completion_tokens int NOT NULL DEFAULT 0,
 ADD COLUMN total_tokens int NOT NULL DEFAULT 0;
