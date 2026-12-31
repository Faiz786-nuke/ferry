CREATE TABLE links (
    id         serial PRIMARY KEY,
    code       varchar(20) NOT NULL UNIQUE,
    url        text NOT NULL,
    clicks     bigint NOT NULL DEFAULT 0,
    weight     numeric(6,2),
    options    jsonb NOT NULL DEFAULT '{}',
    active     boolean NOT NULL DEFAULT true,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE tags (
    link_id integer NOT NULL REFERENCES links(id) ON DELETE CASCADE,
    name    varchar(30) NOT NULL,
    PRIMARY KEY (link_id, name)
);
INSERT INTO links (code, url, clicks, weight, options) VALUES
    ('docs', 'https://docs.example/start', 12, 1.50, '{"color": "red"}'),
    ('home', 'https://example.test/', 0, NULL, '{}');
INSERT INTO tags VALUES (1, 'help'), (1, 'public'), (2, 'public');

