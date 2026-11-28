CREATE TABLE products (
    id                  BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    sku                 TEXT        NOT NULL UNIQUE CHECK (sku ~ '^[A-Z0-9][A-Z0-9._-]{1,63}$'),
    name                TEXT        NOT NULL CHECK (char_length(name) BETWEEN 1 AND 120),
    description         TEXT        NOT NULL DEFAULT '' CHECK (char_length(description) <= 2000),
    price_minor         BIGINT      NOT NULL CHECK (price_minor BETWEEN 0 AND 1000000000000),
    currency            CHAR(3)     NOT NULL CHECK (currency ~ '^[A-Z]{3}$'),
    low_stock_threshold INT         NOT NULL DEFAULT 0 CHECK (low_stock_threshold >= 0),
    version             INT         NOT NULL DEFAULT 1,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE warehouses (
    id         BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    code       TEXT        NOT NULL UNIQUE CHECK (code ~ '^[A-Z0-9][A-Z0-9-]{1,31}$'),
    name       TEXT        NOT NULL CHECK (char_length(name) BETWEEN 1 AND 120),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- One row per product x warehouse. The CHECK is the last line of defence: stock never goes negative.
CREATE TABLE stock_levels (
    product_id   BIGINT      NOT NULL REFERENCES products (id) ON DELETE CASCADE,
    warehouse_id BIGINT      NOT NULL REFERENCES warehouses (id) ON DELETE RESTRICT,
    quantity     INT         NOT NULL DEFAULT 0 CHECK (quantity >= 0),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (product_id, warehouse_id)
);
CREATE INDEX stock_levels_warehouse_idx ON stock_levels (warehouse_id);

CREATE TABLE stock_movements (
    id             BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    product_id     BIGINT      NOT NULL REFERENCES products (id) ON DELETE CASCADE,
    warehouse_id   BIGINT      NOT NULL REFERENCES warehouses (id) ON DELETE RESTRICT,
    kind           TEXT        NOT NULL CHECK (kind IN ('receive', 'ship', 'adjust')),
    quantity_delta INT         NOT NULL CHECK (quantity_delta <> 0),
    quantity_after INT         NOT NULL CHECK (quantity_after >= 0),
    reference      TEXT        NOT NULL DEFAULT '',
    note           TEXT        NOT NULL DEFAULT '',
    actor          TEXT        NOT NULL DEFAULT '',
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX stock_movements_product_idx ON stock_movements (product_id, id DESC);
CREATE INDEX stock_movements_warehouse_idx ON stock_movements (warehouse_id, id DESC);

-- Every committed change that can move a product across its low-stock threshold notifies
-- listeners with the product id. NOTIFY is delivered on commit, so rolled-back movements are silent.
CREATE FUNCTION inventory_notify_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        PERFORM pg_notify('inventory_changed', OLD.id::text);
        RETURN OLD;
    END IF;
    IF TG_TABLE_NAME = 'stock_levels' THEN
        PERFORM pg_notify('inventory_changed', NEW.product_id::text);
    ELSE
        PERFORM pg_notify('inventory_changed', NEW.id::text);
    END IF;
    RETURN NEW;
END $$;

CREATE TRIGGER stock_levels_notify AFTER INSERT OR UPDATE OF quantity ON stock_levels
    FOR EACH ROW EXECUTE FUNCTION inventory_notify_change();
CREATE TRIGGER products_notify AFTER INSERT OR UPDATE OF low_stock_threshold, sku, name OR DELETE ON products
    FOR EACH ROW EXECUTE FUNCTION inventory_notify_change();
