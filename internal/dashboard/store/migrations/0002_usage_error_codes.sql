-- Per-code breakdown of usage_hourly.errors ({"upstream_timeout": 3, ...}),
-- so failed requests can be diagnosed after the fact. Rows written before
-- this migration keep an empty object.
ALTER TABLE usage_hourly ADD COLUMN error_codes jsonb NOT NULL DEFAULT '{}'::jsonb;
