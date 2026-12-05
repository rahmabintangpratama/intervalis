ALTER TABLE schedules
    ADD COLUMN excluded_dates jsonb NOT NULL DEFAULT '[]'::jsonb
        CHECK (jsonb_typeof(excluded_dates) = 'array');

UPDATE schedule_revisions
SET config = config || jsonb_build_object('excluded_dates', '[]'::jsonb)
WHERE NOT (config ? 'excluded_dates');
