ALTER TABLE execution_attempts
    ADD COLUMN IF NOT EXISTS observed_usage jsonb
    CHECK (observed_usage IS NULL OR jsonb_typeof(observed_usage) = 'object');
