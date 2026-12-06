ALTER TABLE execution_attempts
    DROP CONSTRAINT execution_attempts_timeout_seconds_check,
    ADD CONSTRAINT execution_attempts_timeout_seconds_check CHECK (timeout_seconds BETWEEN 0 AND 3600);
