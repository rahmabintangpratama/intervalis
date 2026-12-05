ALTER TABLE scheduled_occurrences
    ADD COLUMN IF NOT EXISTS coalesced_count bigint NOT NULL DEFAULT 1 CHECK (coalesced_count >= 1),
    ADD COLUMN IF NOT EXISTS coalesced_count_is_lower_bound boolean NOT NULL DEFAULT false;
