ALTER TABLE execution_attempts
    ADD COLUMN IF NOT EXISTS effective_limits jsonb
    CHECK (effective_limits IS NULL OR jsonb_typeof(effective_limits) = 'object');
