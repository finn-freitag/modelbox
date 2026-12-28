-- Per-model rate limits of an API key ({"<deployment id>": requests per
-- minute}). They replace the key's general rate limit for these models.
ALTER TABLE api_keys ADD COLUMN model_rate_limits jsonb NOT NULL DEFAULT '{}'::jsonb;
