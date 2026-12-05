ALTER TABLE schedules
    ADD COLUMN IF NOT EXISTS catchup_progress integer NOT NULL DEFAULT 0
    CHECK (catchup_progress >= 0);
