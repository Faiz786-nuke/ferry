CREATE TABLE orders (
    id              bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    customer        text NOT NULL,
    item            text NOT NULL,
    quantity        integer NOT NULL CHECK (quantity > 0),
    price           numeric(12,2) NOT NULL,
    status          text NOT NULL DEFAULT 'new',
    idempotency_key text UNIQUE,
    created_at      timestamptz(3) NOT NULL DEFAULT now(),
    updated_at      timestamptz(3) NOT NULL DEFAULT now()
);
CREATE INDEX orders_customer ON orders (customer, id);

