-- +goose Up
-- How long requests took, for the report that compares the two services. Unlike
-- samples, this is kept for the whole migration.
ALTER TABLE proxies ADD COLUMN performance_seq bigint NOT NULL DEFAULT 0;

CREATE TABLE performance (
    migration_id uuid NOT NULL REFERENCES migrations(id),
    stage        text NOT NULL CHECK (stage IN ('before','during','after')),
    route        text NOT NULL,
    is_new       boolean NOT NULL,
    requests     bigint NOT NULL,
    errors       bigint NOT NULL,
    total_us     bigint NOT NULL,
    max_us       bigint NOT NULL,
    hist         bigint[] NOT NULL,
    since        timestamptz NOT NULL,
    until        timestamptz NOT NULL,
    PRIMARY KEY (migration_id, stage, route, is_new)
);

-- The same without routes, but over time. Slots are short at the start of a
-- step and longer later, so that a move of weeks stays small.
CREATE TABLE performance_slots (
    migration_id uuid NOT NULL REFERENCES migrations(id),
    at           timestamptz NOT NULL,
    stage        text NOT NULL,
    is_new       boolean NOT NULL,
    requests     bigint NOT NULL,
    errors       bigint NOT NULL,
    total_us     bigint NOT NULL,
    max_us       bigint NOT NULL,
    hist         bigint[] NOT NULL,
    PRIMARY KEY (migration_id, at, stage, is_new)
);

-- +goose StatementBegin
CREATE FUNCTION add_hist(a bigint[], b bigint[]) RETURNS bigint[] LANGUAGE sql IMMUTABLE AS $$
    SELECT coalesce(array_agg(coalesce(x, 0) + coalesce(y, 0) ORDER BY i), '{}')
    FROM unnest(a, b) WITH ORDINALITY AS t(x, y, i)
$$;
-- +goose StatementEnd

-- +goose Down
DROP TABLE performance_slots, performance;
DROP FUNCTION add_hist(bigint[], bigint[]);
ALTER TABLE proxies DROP COLUMN performance_seq;
