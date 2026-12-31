-- +goose Up
-- How the answers of the two services compare, by route, since comparing
-- started or a step was last restarted. Never holds a value from an answer.
CREATE TABLE answers (
    migration_id uuid NOT NULL REFERENCES migrations(id),
    route        text NOT NULL,
    compared     bigint NOT NULL,
    mismatched   bigint NOT NULL,
    since        timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (migration_id, route)
);

CREATE TABLE answer_differences (
    migration_id uuid NOT NULL REFERENCES migrations(id),
    route        text NOT NULL,
    kind         text NOT NULL,
    answers      bigint NOT NULL,
    first_at     timestamptz NOT NULL DEFAULT now(),
    last_at      timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (migration_id, route, kind)
);

-- +goose Down
DROP TABLE answer_differences, answers;
