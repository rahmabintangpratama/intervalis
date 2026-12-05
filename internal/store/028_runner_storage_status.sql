ALTER TABLE intervalis_runner_resource_status
    ADD COLUMN storage_telemetry text NOT NULL DEFAULT 'unavailable'
        CHECK (storage_telemetry IN ('available','unavailable','invalid')),
    ADD COLUMN docker_root_free_bytes bigint NOT NULL DEFAULT 0
        CHECK (docker_root_free_bytes >= 0),
    ADD COLUMN minimum_docker_free_bytes bigint NOT NULL DEFAULT 0
        CHECK (minimum_docker_free_bytes >= 0);
