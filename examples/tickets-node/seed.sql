-- The keys are sha256 of 'agent-key', 'user-key' and 'old-key'. For tests only.
INSERT INTO people (name, role, key_hash, active) VALUES
    ('Ada', 'agent', encode(sha256('agent-key'), 'hex'), true),
    ('Bo', 'user', encode(sha256('user-key'), 'hex'), true),
    ('Cy', 'user', encode(sha256('old-key'), 'hex'), false);
INSERT INTO tickets (author_id, title, body, priority, due, cost) VALUES
    (2, 'Printer on fire', 'Please hurry', 'high', '2026-03-29', 12.5),
    (1, 'New keyboard', NULL, 'low', NULL, NULL);
INSERT INTO comments (ticket_id, author_id, text) VALUES (1, 1, 'On my way');
