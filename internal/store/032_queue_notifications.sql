CREATE OR REPLACE FUNCTION intervalis_notify_queued_attempt() RETURNS trigger AS $$
BEGIN
    IF NEW.state = 'queued' THEN
        PERFORM pg_notify('intervalis_queue', NEW.id::text);
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER execution_attempts_notify_queued
    AFTER INSERT ON execution_attempts
    FOR EACH ROW EXECUTE FUNCTION intervalis_notify_queued_attempt();

CREATE OR REPLACE FUNCTION intervalis_notify_released_capacity() RETURNS trigger AS $$
BEGIN
    PERFORM pg_notify('intervalis_queue', NEW.id::text);
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER execution_attempts_notify_released_capacity
    AFTER UPDATE OF state ON execution_attempts
    FOR EACH ROW WHEN (OLD.state IN ('running', 'cancel_requested') AND NEW.state NOT IN ('running', 'cancel_requested'))
    EXECUTE FUNCTION intervalis_notify_released_capacity();
