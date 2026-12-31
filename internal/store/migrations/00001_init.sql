-- +goose Up
CREATE TABLE projects (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name       text NOT NULL UNIQUE CHECK (name ~ '^[a-z0-9][a-z0-9-]{0,62}$'),
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE users (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    issuer     text NOT NULL,
    subject    text NOT NULL,
    email      text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (issuer, subject)
);

-- Membership is by verified email so that people can be added before they first sign in.
CREATE TABLE members (
    project_id uuid NOT NULL REFERENCES projects(id),
    email      text NOT NULL CHECK (email = lower(email)),
    role       text NOT NULL CHECK (role IN ('viewer','operator','approver','admin')),
    PRIMARY KEY (project_id, email)
);

CREATE TABLE sessions (
    hash       bytea PRIMARY KEY,
    user_id    uuid NOT NULL REFERENCES users(id),
    expires_at timestamptz NOT NULL
);

CREATE TABLE api_tokens (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id uuid NOT NULL REFERENCES projects(id),
    name       text NOT NULL,
    hash       bytea NOT NULL UNIQUE,
    role       text NOT NULL CHECK (role IN ('viewer','operator','approver','admin','proxy')),
    -- The person answerable for this token. Used by the two-person rule.
    owner      text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz
);

CREATE TABLE migrations (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id     uuid NOT NULL REFERENCES projects(id),
    name           text NOT NULL CHECK (name ~ '^[a-z0-9][a-z0-9-]{0,62}$'),
    spec           jsonb NOT NULL,
    phase          text NOT NULL DEFAULT 'draft',
    step           integer NOT NULL DEFAULT 0,
    version        bigint NOT NULL DEFAULT 1,
    phase_since    timestamptz NOT NULL DEFAULT now(),
    step_version   bigint NOT NULL DEFAULT 1,
    on_new_data    boolean NOT NULL DEFAULT false,
    paused         boolean NOT NULL DEFAULT false,
    rollback_asked boolean NOT NULL DEFAULT false,
    requested_by   text NOT NULL DEFAULT '',
    approved_by    text NOT NULL DEFAULT '',
    reason         text NOT NULL DEFAULT '',
    hold           jsonb,
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now(),
    UNIQUE (project_id, name)
);

CREATE TABLE leases (
    migration_id uuid PRIMARY KEY REFERENCES migrations(id),
    holder       text NOT NULL,
    epoch        bigint NOT NULL,
    expires_at   timestamptz NOT NULL
);

CREATE TABLE proxies (
    id             text NOT NULL,
    migration_id   uuid NOT NULL REFERENCES migrations(id),
    last_seen      timestamptz NOT NULL DEFAULT now(),
    config_version bigint NOT NULL,
    hold_id        text NOT NULL DEFAULT '',
    hold_state     text NOT NULL DEFAULT '',
    breaker_open   boolean NOT NULL DEFAULT false,
    PRIMARY KEY (migration_id, id)
);

CREATE TABLE samples (
    migration_id   uuid NOT NULL REFERENCES migrations(id),
    proxy_id       text NOT NULL,
    seq            bigint NOT NULL,
    config_version bigint NOT NULL,
    at             timestamptz NOT NULL DEFAULT now(),
    legacy_reqs    bigint NOT NULL,
    legacy_errs    bigint NOT NULL,
    legacy_hist    bigint[] NOT NULL,
    candidate_reqs bigint NOT NULL,
    candidate_errs bigint NOT NULL,
    candidate_hist bigint[] NOT NULL,
    compared       bigint NOT NULL,
    mismatched     bigint NOT NULL,
    PRIMARY KEY (migration_id, proxy_id, seq)
);
CREATE INDEX samples_recent ON samples (migration_id, at);

CREATE TABLE data_status (
    migration_id uuid PRIMARY KEY REFERENCES migrations(id),
    preflight_ok boolean NOT NULL DEFAULT false,
    problems     jsonb NOT NULL DEFAULT '[]',
    copy_done    boolean NOT NULL DEFAULT false,
    lag_bytes    bigint NOT NULL DEFAULT 0,
    verified_at  timestamptz,
    rows_checked bigint NOT NULL DEFAULT 0,
    differences  bigint NOT NULL DEFAULT 0,
    examples     jsonb NOT NULL DEFAULT '[]',
    cleaned      text NOT NULL DEFAULT '',
    updated_at   timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE cutover_steps (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    migration_id uuid NOT NULL REFERENCES migrations(id),
    hold_id      text NOT NULL,
    step         text NOT NULL,
    ok           boolean NOT NULL,
    detail       text NOT NULL DEFAULT '',
    took_ms      bigint NOT NULL,
    at           timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX cutover_steps_migration ON cutover_steps (migration_id, id);

CREATE TABLE audit_events (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    project_id   uuid NOT NULL REFERENCES projects(id),
    migration_id uuid REFERENCES migrations(id),
    actor        text NOT NULL,
    action       text NOT NULL,
    detail       jsonb NOT NULL DEFAULT '{}',
    at           timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX audit_events_project ON audit_events (project_id, id DESC);
CREATE INDEX audit_events_migration ON audit_events (migration_id, id DESC);

-- +goose StatementBegin
CREATE FUNCTION audit_is_append_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'audit_events is append-only';
END $$;
-- +goose StatementEnd
CREATE TRIGGER audit_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON audit_events
    FOR EACH STATEMENT EXECUTE FUNCTION audit_is_append_only();

-- +goose Down
DROP TABLE audit_events, cutover_steps, data_status, samples, proxies, leases,
    migrations, api_tokens, sessions, members, users, projects;
DROP FUNCTION audit_is_append_only();
