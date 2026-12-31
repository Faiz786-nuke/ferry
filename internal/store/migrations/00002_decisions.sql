-- +goose Up
-- Every column has a default, so the previous version of Ferry keeps working
-- while an upgrade is rolling out.
ALTER TABLE migrations ADD COLUMN baseline jsonb NOT NULL DEFAULT '{"requests": 0, "errors": 0}';
ALTER TABLE proxies ADD COLUMN breaker_run jsonb NOT NULL DEFAULT '{"requests": 0, "errors": 0}';

-- What Ferry knew each time it applied its rules, so a decision can be repeated.
CREATE TABLE decisions (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    migration_id uuid NOT NULL REFERENCES migrations(id),
    at           timestamptz NOT NULL,
    state        jsonb NOT NULL,
    observation  jsonb NOT NULL,
    decision     jsonb NOT NULL
);
CREATE INDEX decisions_migration ON decisions (migration_id, id);

-- +goose Down
DROP TABLE decisions;
ALTER TABLE proxies DROP COLUMN breaker_run;
ALTER TABLE migrations DROP COLUMN baseline;
