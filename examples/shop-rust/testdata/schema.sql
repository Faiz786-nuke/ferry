CREATE TABLE users (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    email      text NOT NULL UNIQUE,
    name       text NOT NULL,
    password   text NOT NULL,
    role       text NOT NULL DEFAULT 'customer',
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE products (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name        text NOT NULL,
    description text,
    price       numeric(10,2) NOT NULL CHECK (price >= 0),
    stock       integer NOT NULL CHECK (stock >= 0),
    tags        text[] NOT NULL DEFAULT '{}',
    archived    boolean NOT NULL DEFAULT false,
    updated_at  timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE cart_items (
    user_id    bigint NOT NULL REFERENCES users,
    product_id bigint NOT NULL REFERENCES products,
    quantity   integer NOT NULL CHECK (quantity > 0),
    PRIMARY KEY (user_id, product_id)
);
CREATE TABLE orders (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id    bigint NOT NULL REFERENCES users,
    status     text NOT NULL DEFAULT 'placed',
    total      numeric(12,2) NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE order_items (
    order_id   bigint NOT NULL REFERENCES orders,
    product_id bigint NOT NULL REFERENCES products,
    quantity   integer NOT NULL,
    price      numeric(10,2) NOT NULL,
    PRIMARY KEY (order_id, product_id)
);
-- The password of the administrator is "correct horse". It is only for tests.
INSERT INTO users (email, name, password, role) VALUES ('admin@shop.example', 'Admin',
    'a1b2c3d4e5f60718:78623aec0a5dcd3ff254c3c7f6f02c566d84ecec1f606787165d301b321cb4db', 'admin');
INSERT INTO products (name, description, price, stock, tags) VALUES
    ('Desk lamp', 'Warm light', 29.90, 12, '{light,desk}'),
    ('Chair', NULL, 149.00, 3, '{seat}'),
    ('Notebook <A5>', 'Paper & "ink"', 4.50, 200, '{paper,desk}'),
    ('Pen', '', 1.20, 0, '{}'),
    ('Café table', 'Round, 60 cm', 89.99, 5, '{table}'),
    ('Shelf', 'Oak', 220.00, 1, '{wood,storage}');

