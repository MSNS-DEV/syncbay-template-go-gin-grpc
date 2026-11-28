// Package store is the PostgreSQL persistence layer (pgx v5, parameterised queries only).
package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/inventory"
)

// NotifyChannel is the LISTEN/NOTIFY channel the triggers in 0001_init.sql publish product ids on.
const NotifyChannel = "inventory_changed"

// Store wraps the connection pool.
type Store struct {
	Pool *pgxpool.Pool
}

// Connect opens a pool with maxConns connections (not yet verified).
func Connect(ctx context.Context, url string, maxConns int32) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("DATABASE_URL: %w", err)
	}
	cfg.MaxConns = maxConns
	cfg.MinConns = 0
	cfg.MaxConnIdleTime = 5 * time.Minute
	cfg.ConnConfig.RuntimeParams["application_name"] = "go-gin-grpc-inventory"
	return pgxpool.NewWithConfig(ctx, cfg)
}

// Ping runs SELECT 1.
func (s *Store) Ping(ctx context.Context) error {
	var one int
	return s.Pool.QueryRow(ctx, "SELECT 1").Scan(&one)
}

func isUnique(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "23505"
}

const productCols = `p.id, p.sku, p.name, p.description, p.price_minor, p.currency, p.low_stock_threshold,
	COALESCE((SELECT SUM(quantity) FROM stock_levels sl WHERE sl.product_id = p.id), 0)::BIGINT AS on_hand,
	p.version, p.created_at, p.updated_at`

func scanProduct(row pgx.Row) (inventory.Product, error) {
	var p inventory.Product
	err := row.Scan(&p.ID, &p.SKU, &p.Name, &p.Description, &p.PriceMinor, &p.Currency, &p.LowStockThreshold,
		&p.OnHand, &p.Version, &p.CreatedAt, &p.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, inventory.ErrNotFound
	}
	return p, err
}

// CreateProduct inserts a validated product.
func (s *Store) CreateProduct(ctx context.Context, in inventory.ProductInput) (inventory.Product, error) {
	p, err := scanProduct(s.Pool.QueryRow(ctx, `
		WITH p AS (
			INSERT INTO products (sku, name, description, price_minor, currency, low_stock_threshold)
			VALUES ($1, $2, $3, $4, $5, $6) RETURNING *)
		SELECT p.id, p.sku, p.name, p.description, p.price_minor, p.currency, p.low_stock_threshold,
			0::BIGINT, p.version, p.created_at, p.updated_at FROM p`,
		in.SKU, in.Name, in.Description, in.PriceMinor, in.Currency, in.LowStockThreshold))
	if isUnique(err) {
		return p, fmt.Errorf("sku %s: %w", in.SKU, inventory.ErrAlreadyExists)
	}
	return p, err
}

// GetProduct loads one product by id.
func (s *Store) GetProduct(ctx context.Context, id int64) (inventory.Product, error) {
	return scanProduct(s.Pool.QueryRow(ctx, `SELECT `+productCols+` FROM products p WHERE p.id = $1`, id))
}

// GetProductBySKU loads one product by SKU (case-insensitive input).
func (s *Store) GetProductBySKU(ctx context.Context, sku string) (inventory.Product, error) {
	return scanProduct(s.Pool.QueryRow(ctx, `SELECT `+productCols+` FROM products p WHERE p.sku = $1`,
		strings.ToUpper(strings.TrimSpace(sku))))
}

// ProductFilter selects a page of products ordered by id.
type ProductFilter struct {
	Limit    int
	AfterID  int64
	Query    string
	Currency string
	LowOnly  bool
}

// ListProducts returns one page and the id to continue after (0 = no more pages).
func (s *Store) ListProducts(ctx context.Context, f ProductFilter) ([]inventory.Product, int64, error) {
	var like any
	if q := strings.TrimSpace(f.Query); q != "" {
		like = "%" + escapeLike(q) + "%"
	}
	var cur any
	if f.Currency != "" {
		cur = f.Currency
	}
	rows, err := s.Pool.Query(ctx, `
		SELECT * FROM (SELECT `+productCols+` FROM products p
			WHERE p.id > $1
			  AND ($2::TEXT IS NULL OR p.sku ILIKE $2 OR p.name ILIKE $2)
			  AND ($3::TEXT IS NULL OR p.currency = $3)) x
		WHERE NOT $4 OR (x.low_stock_threshold > 0 AND x.on_hand <= x.low_stock_threshold)
		ORDER BY x.id LIMIT $5`,
		f.AfterID, like, cur, f.LowOnly, f.Limit+1)
	if err != nil {
		return nil, 0, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (inventory.Product, error) { return scanProduct(r) })
	if err != nil {
		return nil, 0, err
	}
	var next int64
	if len(out) > f.Limit {
		out = out[:f.Limit]
		next = out[len(out)-1].ID
	}
	return out, next, nil
}

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// UpdateProduct applies a patch when version matches the stored version, and bumps it.
func (s *Store) UpdateProduct(ctx context.Context, id int64, p inventory.ProductPatch) (inventory.Product, error) {
	tag, err := s.Pool.Exec(ctx, `
		UPDATE products SET
			name = COALESCE($3, name),
			description = COALESCE($4, description),
			price_minor = COALESCE($5, price_minor),
			currency = COALESCE($6, currency),
			low_stock_threshold = COALESCE($7, low_stock_threshold),
			version = version + 1,
			updated_at = now()
		WHERE id = $1 AND version = $2`,
		id, p.Version, p.Name, p.Description, p.PriceMinor, p.Currency, p.LowStockThreshold)
	if err != nil {
		return inventory.Product{}, err
	}
	if tag.RowsAffected() == 0 {
		if _, err := s.GetProduct(ctx, id); err != nil {
			return inventory.Product{}, err
		}
		return inventory.Product{}, inventory.ErrVersionConflict
	}
	return s.GetProduct(ctx, id)
}

// DeleteProduct removes a product with no stock on hand when version matches.
func (s *Store) DeleteProduct(ctx context.Context, id int64, version int32) error {
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		var current int32
		err := tx.QueryRow(ctx, `SELECT version FROM products WHERE id = $1 FOR UPDATE`, id).Scan(&current)
		if errors.Is(err, pgx.ErrNoRows) {
			return inventory.ErrNotFound
		}
		if err != nil {
			return err
		}
		if current != version {
			return inventory.ErrVersionConflict
		}
		// Lock the stock rows too, so a concurrent receive cannot slip in between check and delete.
		rows, err := tx.Query(ctx, `SELECT quantity FROM stock_levels WHERE product_id = $1 FOR UPDATE`, id)
		if err != nil {
			return err
		}
		qtys, err := pgx.CollectRows(rows, pgx.RowTo[int32])
		if err != nil {
			return err
		}
		var total int64
		for _, q := range qtys {
			total += int64(q)
		}
		if total > 0 {
			return fmt.Errorf("%w (%d units)", inventory.ErrHasStock, total)
		}
		_, err = tx.Exec(ctx, `DELETE FROM products WHERE id = $1`, id)
		return err
	})
}

// CreateWarehouse inserts a validated warehouse.
func (s *Store) CreateWarehouse(ctx context.Context, in inventory.WarehouseInput) (inventory.Warehouse, error) {
	var w inventory.Warehouse
	err := s.Pool.QueryRow(ctx, `INSERT INTO warehouses (code, name) VALUES ($1, $2) RETURNING id, code, name, created_at`,
		in.Code, in.Name).Scan(&w.ID, &w.Code, &w.Name, &w.CreatedAt)
	if isUnique(err) {
		return w, fmt.Errorf("warehouse %s: %w", in.Code, inventory.ErrAlreadyExists)
	}
	return w, err
}

// MaxWarehouses bounds ListWarehouses.
const MaxWarehouses = 500

// ListWarehouses returns warehouses ordered by code.
func (s *Store) ListWarehouses(ctx context.Context) ([]inventory.Warehouse, error) {
	rows, err := s.Pool.Query(ctx, `SELECT id, code, name, created_at FROM warehouses ORDER BY code LIMIT $1`, MaxWarehouses)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (inventory.Warehouse, error) {
		var w inventory.Warehouse
		err := r.Scan(&w.ID, &w.Code, &w.Name, &w.CreatedAt)
		return w, err
	})
}

// GetStock returns the stock of a product in every warehouse that has held it.
func (s *Store) GetStock(ctx context.Context, productID int64) ([]inventory.StockLevel, int64, error) {
	var exists bool
	if err := s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM products WHERE id = $1)`, productID).Scan(&exists); err != nil {
		return nil, 0, err
	}
	if !exists {
		return nil, 0, inventory.ErrNotFound
	}
	rows, err := s.Pool.Query(ctx, `
		SELECT sl.product_id, sl.warehouse_id, w.code, w.name, sl.quantity, sl.updated_at
		FROM stock_levels sl JOIN warehouses w ON w.id = sl.warehouse_id
		WHERE sl.product_id = $1 ORDER BY w.code`, productID)
	if err != nil {
		return nil, 0, err
	}
	levels, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (inventory.StockLevel, error) {
		var l inventory.StockLevel
		err := r.Scan(&l.ProductID, &l.WarehouseID, &l.WarehouseCode, &l.WarehouseName, &l.Quantity, &l.UpdatedAt)
		return l, err
	})
	var total int64
	for _, l := range levels {
		total += int64(l.Quantity)
	}
	return levels, total, err
}

// RecordMovement applies a validated movement atomically: the stock row is locked with
// SELECT … FOR UPDATE, so concurrent ships of the same product × warehouse serialise and stock
// never goes negative. The movement row and the new level are written in the same transaction.
func (s *Store) RecordMovement(ctx context.Context, in inventory.MovementInput, delta int32, actor string) (inventory.Movement, inventory.StockLevel, error) {
	var m inventory.Movement
	var lvl inventory.StockLevel
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		var productOK bool
		var code, name *string
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM products WHERE id = $1),
				(SELECT code FROM warehouses WHERE id = $2), (SELECT name FROM warehouses WHERE id = $2)`,
			in.ProductID, in.WarehouseID).Scan(&productOK, &code, &name); err != nil {
			return err
		}
		if !productOK {
			return fmt.Errorf("product %d: %w", in.ProductID, inventory.ErrNotFound)
		}
		if code == nil {
			return fmt.Errorf("warehouse %d: %w", in.WarehouseID, inventory.ErrNotFound)
		}
		// Make sure the row exists, then lock it. Only a receive or a positive adjust can create stock,
		// but inserting the zero row first keeps one code path; a refused movement rolls it back.
		if _, err := tx.Exec(ctx, `INSERT INTO stock_levels (product_id, warehouse_id) VALUES ($1, $2)
				ON CONFLICT DO NOTHING`, in.ProductID, in.WarehouseID); err != nil {
			return err
		}
		var current int32
		if err := tx.QueryRow(ctx, `SELECT quantity FROM stock_levels WHERE product_id = $1 AND warehouse_id = $2 FOR UPDATE`,
			in.ProductID, in.WarehouseID).Scan(&current); err != nil {
			return err
		}
		next, err := inventory.ApplyDelta(current, delta)
		if err != nil {
			return err
		}
		lvl = inventory.StockLevel{ProductID: in.ProductID, WarehouseID: in.WarehouseID, WarehouseCode: *code, WarehouseName: *name, Quantity: next}
		if err := tx.QueryRow(ctx, `UPDATE stock_levels SET quantity = $3, updated_at = now()
				WHERE product_id = $1 AND warehouse_id = $2 RETURNING updated_at`,
			in.ProductID, in.WarehouseID, next).Scan(&lvl.UpdatedAt); err != nil {
			return err
		}
		m = inventory.Movement{ProductID: in.ProductID, WarehouseID: in.WarehouseID, Kind: in.Kind, QuantityDelta: delta,
			QuantityAfter: next, Reference: in.Reference, Note: in.Note, Actor: actor}
		return tx.QueryRow(ctx, `INSERT INTO stock_movements
				(product_id, warehouse_id, kind, quantity_delta, quantity_after, reference, note, actor)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8) RETURNING id, created_at`,
			in.ProductID, in.WarehouseID, string(in.Kind), delta, next, in.Reference, in.Note, actor).Scan(&m.ID, &m.CreatedAt)
	})
	return m, lvl, err
}

// MovementFilter selects a page of movements, newest first.
type MovementFilter struct {
	Limit       int
	BeforeID    int64
	ProductID   int64
	WarehouseID int64
	Kind        inventory.MovementKind
}

// ListMovements returns one page (newest first) and the id to continue before (0 = no more).
func (s *Store) ListMovements(ctx context.Context, f MovementFilter) ([]inventory.Movement, int64, error) {
	var kind any
	if f.Kind != "" {
		kind = string(f.Kind)
	}
	rows, err := s.Pool.Query(ctx, `
		SELECT id, product_id, warehouse_id, kind, quantity_delta, quantity_after, reference, note, actor, created_at
		FROM stock_movements
		WHERE ($1 = 0 OR id < $1) AND ($2 = 0 OR product_id = $2) AND ($3 = 0 OR warehouse_id = $3)
		  AND ($4::TEXT IS NULL OR kind = $4)
		ORDER BY id DESC LIMIT $5`, f.BeforeID, f.ProductID, f.WarehouseID, kind, f.Limit+1)
	if err != nil {
		return nil, 0, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (inventory.Movement, error) {
		var m inventory.Movement
		var k string
		err := r.Scan(&m.ID, &m.ProductID, &m.WarehouseID, &k, &m.QuantityDelta, &m.QuantityAfter, &m.Reference, &m.Note, &m.Actor, &m.CreatedAt)
		m.Kind = inventory.MovementKind(k)
		return m, err
	})
	if err != nil {
		return nil, 0, err
	}
	var next int64
	if len(out) > f.Limit {
		out = out[:f.Limit]
		next = out[len(out)-1].ID
	}
	return out, next, nil
}

const lowStockSelect = `SELECT p.id, p.sku, p.name, COALESCE(SUM(sl.quantity), 0)::BIGINT, p.low_stock_threshold
	FROM products p LEFT JOIN stock_levels sl ON sl.product_id = p.id`

func scanLow(r pgx.CollectableRow) (inventory.LowStockItem, error) {
	var it inventory.LowStockItem
	err := r.Scan(&it.ProductID, &it.SKU, &it.Name, &it.OnHand, &it.Threshold)
	return it, err
}

// MaxLowStockItems bounds the low-stock list and stream snapshot.
const MaxLowStockItems = 1000

// LowStock lists every product at or below its threshold, lowest relative stock first.
func (s *Store) LowStock(ctx context.Context) ([]inventory.LowStockItem, error) {
	rows, err := s.Pool.Query(ctx, lowStockSelect+`
		WHERE p.low_stock_threshold > 0
		GROUP BY p.id HAVING COALESCE(SUM(sl.quantity), 0) <= p.low_stock_threshold
		ORDER BY COALESCE(SUM(sl.quantity), 0)::FLOAT / p.low_stock_threshold, p.sku LIMIT $1`, MaxLowStockItems)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanLow)
}

// LowStockStatus returns the current totals of one product; ok is false when it no longer exists.
func (s *Store) LowStockStatus(ctx context.Context, productID int64) (inventory.LowStockItem, bool, error) {
	rows, err := s.Pool.Query(ctx, lowStockSelect+` WHERE p.id = $1 GROUP BY p.id`, productID)
	if err != nil {
		return inventory.LowStockItem{}, false, err
	}
	items, err := pgx.CollectRows(rows, scanLow)
	if err != nil || len(items) == 0 {
		return inventory.LowStockItem{}, false, err
	}
	return items[0], true, nil
}

// Stats are the inventory gauges exported on /metrics.
type Stats struct {
	Products, Warehouses, UnitsOnHand, LowStockProducts int64
}

// Stats counts products, warehouses, units and low-stock products in one round trip.
func (s *Store) Stats(ctx context.Context) (Stats, error) {
	var st Stats
	err := s.Pool.QueryRow(ctx, `
		SELECT (SELECT COUNT(*) FROM products), (SELECT COUNT(*) FROM warehouses),
		       (SELECT COALESCE(SUM(quantity), 0) FROM stock_levels)::BIGINT,
		       (SELECT COUNT(*) FROM (`+lowStockSelect+` WHERE p.low_stock_threshold > 0 GROUP BY p.id
		            HAVING COALESCE(SUM(sl.quantity), 0) <= p.low_stock_threshold) low)`).
		Scan(&st.Products, &st.Warehouses, &st.UnitsOnHand, &st.LowStockProducts)
	return st, err
}
