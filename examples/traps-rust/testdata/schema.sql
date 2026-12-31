CREATE TABLE accounts (
    id      bigint PRIMARY KEY,
    name    text NOT NULL,
    nick    text,
    balance bigint NOT NULL,
    rate    numeric NOT NULL,
    data    jsonb NOT NULL DEFAULT '{}',
    since   timestamptz NOT NULL
);
INSERT INTO accounts VALUES
    (1, 'Ada', 'countess', 9007199254740993, 0.10, '{"b": 1, "a": [1.0, 2], "big": 12345678901234567890}', '2024-02-29 23:59:59.999+00'),
    (2, 'Ünal 😀', NULL, -5, 12.500, '{"x": null}', '1999-12-31 23:00:00+00'),
    (9007199254740993, 'Large', '', 0, 1e-7, '[]', '2024-07-01 12:00:00.5+00');
CREATE TABLE votes (option text PRIMARY KEY, n integer NOT NULL);

