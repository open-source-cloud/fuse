-- Tables and made-up data for the examples in this folder (PostgreSQL).
CREATE TABLE orders (
    id         integer GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    customer   text NOT NULL,
    total      numeric(12, 2) NOT NULL,
    ordered_at timestamptz NOT NULL
);

INSERT INTO orders (customer, total, ordered_at) VALUES
    ('Blue Bakery', 120.50, now() - interval '1 day'),
    ('Blue Bakery', 80.25, now() - interval '3 days'),
    ('Corner Books', 340.00, now() - interval '2 days'),
    ('Green Garden', 59.90, now() - interval '6 days'),
    ('Corner Books', 999.00, now() - interval '20 days');

CREATE TABLE feedback (
    id          integer GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    customer    text NOT NULL,
    message     text NOT NULL,
    label       text NOT NULL,
    received_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE purchase_orders (
    id              integer GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    supplier_tax_id text NOT NULL,
    total           numeric(12, 2) NOT NULL,
    status          text NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'invoiced'))
);

INSERT INTO purchase_orders (supplier_tax_id, total) VALUES ('11222333000181', 112.30);

CREATE TABLE payments (
    id                integer GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    purchase_order_id integer NOT NULL REFERENCES purchase_orders (id),
    amount            numeric(12, 2) NOT NULL,
    invoice_key       text NOT NULL UNIQUE,
    due_on            date NOT NULL
);
