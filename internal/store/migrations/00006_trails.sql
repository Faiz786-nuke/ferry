-- +goose Up
-- Single requests worth a look: failed, retried, answered differently, held,
-- traced by the caller, or the slowest of a second. Never holds a path.
CREATE TABLE kept_requests (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    migration_id uuid NOT NULL REFERENCES migrations(id),
    request_id   text NOT NULL,
    trace_id     text NOT NULL,
    kept         text NOT NULL,
    at           timestamptz NOT NULL,
    record       jsonb NOT NULL
);
CREATE INDEX kept_requests_newest ON kept_requests (migration_id, at DESC, id DESC);
CREATE INDEX kept_requests_by_id ON kept_requests (migration_id, request_id);
CREATE INDEX kept_requests_by_trace ON kept_requests (migration_id, trace_id) WHERE trace_id <> '';

-- Which API request or worker step caused an entry, as its log lines call it.
ALTER TABLE audit_events ADD COLUMN request_id text NOT NULL DEFAULT '';

-- The code of both services by route, made by the converter.
CREATE TABLE code_comparisons (
    migration_id uuid PRIMARY KEY REFERENCES migrations(id),
    data         jsonb NOT NULL,
    saved_by     text NOT NULL,
    saved_at     timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE code_comparisons, kept_requests;
ALTER TABLE audit_events DROP COLUMN request_id;
