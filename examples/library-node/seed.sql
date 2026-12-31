INSERT INTO "Author" (name) VALUES ('Ursula Example'), ('Bram Sample');
INSERT INTO "Book" (isbn, title, "authorId", copies, price, published, topics) VALUES
    ('9780000000001', 'The First Ferry', 1, 2, 12.50, '1999-05-01', '{travel,ships}'),
    ('9780000000002', 'Zero Downtime', 2, 1, 40.00, NULL, '{}');
INSERT INTO "Member" (id, email, level) VALUES
    ('00000000-0000-4000-8000-000000000001', 'gold@library.example', 'gold'),
    ('00000000-0000-4000-8000-000000000002', 'basic@library.example', 'basic');
INSERT INTO "Loan" ("bookId", "memberId", "takenAt") VALUES (1, '00000000-0000-4000-8000-000000000002', '2026-01-02T03:04:05.678Z');
