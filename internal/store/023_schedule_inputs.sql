ALTER TABLE schedules
    ADD COLUMN inputs jsonb NOT NULL DEFAULT '{}'::jsonb
    CHECK (jsonb_typeof(inputs) = 'object' AND octet_length(inputs::text) <= 32768);
