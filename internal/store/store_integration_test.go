//go:build integration

package store_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/inventory"
	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/store"
	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/testdb"
)

var ctx = context.Background()

func mustProduct(t *testing.T, st *store.Store, sku string, threshold int32) inventory.Product {
	t.Helper()
	in, err := inventory.ProductInput{SKU: sku, Name: "Product " + sku, PriceMinor: 1999, Currency: "USD", LowStockThreshold: threshold}.Normalize()
	if err != nil {
		t.Fatal(err)
	}
	p, err := st.CreateProduct(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func mustWarehouse(t *testing.T, st *store.Store, code string) inventory.Warehouse {
	t.Helper()
	w, err := st.CreateWarehouse(ctx, inventory.WarehouseInput{Code: code, Name: "Warehouse " + code})
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func move(st *store.Store, p, w int64, kind inventory.MovementKind, qty int32) (inventory.Movement, inventory.StockLevel, error) {
	in, delta, err := inventory.MovementInput{ProductID: p, WarehouseID: w, Kind: kind, Quantity: qty, Reference: "T-1"}.Normalize()
	if err != nil {
		return inventory.Movement{}, inventory.StockLevel{}, err
	}
	return st.RecordMovement(ctx, in, delta, "test")
}

func TestMigrateIsIdempotent(t *testing.T) {
	st, _ := testdb.Fresh(t, "inv_store_migrate", 5)
	for range 2 {
		if err := store.Migrate(ctx, st.Pool, testdb.Quiet); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := st.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM schema_migrations`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("schema_migrations rows = %d (%v)", n, err)
	}
}

func TestProductLifecycle(t *testing.T) {
	st, _ := testdb.Fresh(t, "inv_store_products", 5)
	p := mustProduct(t, st, "ab-1", 3)
	if p.SKU != "AB-1" || p.Version != 1 || p.OnHand != 0 {
		t.Fatalf("created: %+v", p)
	}
	if _, err := st.CreateProduct(ctx, inventory.ProductInput{SKU: "AB-1", Name: "dup", Currency: "USD"}); !errors.Is(err, inventory.ErrAlreadyExists) {
		t.Fatalf("duplicate sku: %v", err)
	}
	if got, err := st.GetProductBySKU(ctx, "ab-1"); err != nil || got.ID != p.ID {
		t.Fatalf("by sku: %v %v", got, err)
	}
	if _, err := st.GetProduct(ctx, 999999); !errors.Is(err, inventory.ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}

	name := "Renamed"
	upd, err := st.UpdateProduct(ctx, p.ID, inventory.ProductPatch{Version: 1, Name: &name})
	if err != nil || upd.Name != "Renamed" || upd.Version != 2 {
		t.Fatalf("update: %+v %v", upd, err)
	}
	if _, err := st.UpdateProduct(ctx, p.ID, inventory.ProductPatch{Version: 1, Name: &name}); !errors.Is(err, inventory.ErrVersionConflict) {
		t.Fatalf("stale version: %v", err)
	}
	if _, err := st.UpdateProduct(ctx, 999999, inventory.ProductPatch{Version: 1, Name: &name}); !errors.Is(err, inventory.ErrNotFound) {
		t.Fatalf("update missing: %v", err)
	}

	w := mustWarehouse(t, st, "W-1")
	if _, _, err := move(st, p.ID, w.ID, inventory.Receive, 2); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteProduct(ctx, p.ID, 2); !errors.Is(err, inventory.ErrHasStock) {
		t.Fatalf("delete with stock: %v", err)
	}
	if _, _, err := move(st, p.ID, w.ID, inventory.Ship, 2); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteProduct(ctx, p.ID, 1); !errors.Is(err, inventory.ErrVersionConflict) {
		t.Fatalf("delete stale: %v", err)
	}
	if err := st.DeleteProduct(ctx, p.ID, 2); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := st.GetProduct(ctx, p.ID); !errors.Is(err, inventory.ErrNotFound) {
		t.Fatalf("still there: %v", err)
	}
}

func TestListProductsPaginationAndFilters(t *testing.T) {
	st, _ := testdb.Fresh(t, "inv_store_list", 5)
	w := mustWarehouse(t, st, "W-1")
	for i, sku := range []string{"CAB-1", "CAB-2", "CAB-3", "DESK-1", "LAMP_1"} {
		p := mustProduct(t, st, sku, 5)
		if i%2 == 0 {
			if _, _, err := move(st, p.ID, w.ID, inventory.Receive, 10); err != nil {
				t.Fatal(err)
			}
		}
	}
	var seen []string
	var after int64
	for page := 0; ; page++ {
		items, next, err := st.ListProducts(ctx, store.ProductFilter{Limit: 2, AfterID: after})
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range items {
			seen = append(seen, p.SKU)
		}
		if next == 0 {
			break
		}
		after = next
		if page > 5 {
			t.Fatal("pagination does not terminate")
		}
	}
	if len(seen) != 5 || seen[0] != "CAB-1" || seen[4] != "LAMP_1" {
		t.Fatalf("pages: %v", seen)
	}
	cab, _, _ := st.ListProducts(ctx, store.ProductFilter{Limit: 10, Query: "cab"})
	if len(cab) != 3 {
		t.Fatalf("q=cab: %d", len(cab))
	}
	// "_" is matched literally, not as a LIKE wildcard.
	under, _, _ := st.ListProducts(ctx, store.ProductFilter{Limit: 10, Query: "P_1"})
	if len(under) != 1 || under[0].SKU != "LAMP_1" {
		t.Fatalf("q=P_1: %+v", under)
	}
	low, _, _ := st.ListProducts(ctx, store.ProductFilter{Limit: 10, LowOnly: true})
	if len(low) != 2 { // CAB-2 and DESK-1 have 0 <= 5
		t.Fatalf("low only: %d", len(low))
	}
	items, _ := st.LowStock(ctx)
	if len(items) != 2 {
		t.Fatalf("LowStock: %+v", items)
	}
	stats, err := st.Stats(ctx)
	if err != nil || stats.Products != 5 || stats.Warehouses != 1 || stats.UnitsOnHand != 30 || stats.LowStockProducts != 2 {
		t.Fatalf("stats: %+v %v", stats, err)
	}
}

func TestMovementRules(t *testing.T) {
	st, _ := testdb.Fresh(t, "inv_store_moves", 5)
	p := mustProduct(t, st, "M-1", 0)
	w := mustWarehouse(t, st, "W-1")
	if _, _, err := move(st, p.ID, w.ID, inventory.Ship, 1); !errors.Is(err, inventory.ErrInsufficientStock) {
		t.Fatalf("ship from empty: %v", err)
	}
	// The refused movement must leave neither a stock row with stock nor a movement row.
	levels, total, _ := st.GetStock(ctx, p.ID)
	if total != 0 || len(levels) != 0 {
		t.Fatalf("refused movement left state: %+v", levels)
	}
	if _, _, err := move(st, 999999, w.ID, inventory.Receive, 1); !errors.Is(err, inventory.ErrNotFound) {
		t.Fatalf("unknown product: %v", err)
	}
	if _, _, err := move(st, p.ID, 999999, inventory.Receive, 1); !errors.Is(err, inventory.ErrNotFound) {
		t.Fatalf("unknown warehouse: %v", err)
	}
	m, lvl, err := move(st, p.ID, w.ID, inventory.Receive, 7)
	if err != nil || m.QuantityAfter != 7 || lvl.Quantity != 7 || lvl.WarehouseCode != "W-1" || m.Actor != "test" {
		t.Fatalf("receive: %+v %+v %v", m, lvl, err)
	}
	if _, lvl, err = move(st, p.ID, w.ID, inventory.Adjust, -2); err != nil || lvl.Quantity != 5 {
		t.Fatalf("adjust: %+v %v", lvl, err)
	}
	if _, _, err := move(st, p.ID, w.ID, inventory.Adjust, -6); !errors.Is(err, inventory.ErrInsufficientStock) {
		t.Fatalf("adjust below zero: %v", err)
	}
	ms, next, err := st.ListMovements(ctx, store.MovementFilter{Limit: 1, ProductID: p.ID})
	if err != nil || len(ms) != 1 || ms[0].Kind != inventory.Adjust || next == 0 {
		t.Fatalf("list newest first: %+v %d %v", ms, next, err)
	}
	ms, next, _ = st.ListMovements(ctx, store.MovementFilter{Limit: 5, BeforeID: next})
	if len(ms) != 1 || ms[0].Kind != inventory.Receive || next != 0 {
		t.Fatalf("second page: %+v %d", ms, next)
	}
	ms, _, _ = st.ListMovements(ctx, store.MovementFilter{Limit: 5, Kind: inventory.Ship})
	if len(ms) != 0 {
		t.Fatalf("kind filter: %+v", ms)
	}
}

// TestConcurrentShipsNeverOversell runs 50 goroutines shipping from a level of 30 units: exactly 30
// succeed, the rest fail with ErrInsufficientStock, and the level and history stay consistent.
func TestConcurrentShipsNeverOversell(t *testing.T) {
	st, _ := testdb.Fresh(t, "inv_store_concurrency", 20)
	p := mustProduct(t, st, "HOT-1", 0)
	w := mustWarehouse(t, st, "W-1")
	if _, _, err := move(st, p.ID, w.ID, inventory.Receive, 30); err != nil {
		t.Fatal(err)
	}
	const workers = 50
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok, refused := 0, 0
	start := make(chan struct{})
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, _, err := move(st, p.ID, w.ID, inventory.Ship, 1)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				ok++
			case errors.Is(err, inventory.ErrInsufficientStock):
				refused++
			default:
				t.Errorf("unexpected error: %v", err)
			}
		}()
	}
	close(start)
	wg.Wait()
	if ok != 30 || refused != 20 {
		t.Fatalf("ok=%d refused=%d, want 30/20", ok, refused)
	}
	_, total, _ := st.GetStock(ctx, p.ID)
	if total != 0 {
		t.Fatalf("final stock %d", total)
	}
	var n, sum int64
	var minAfter int32
	if err := st.Pool.QueryRow(ctx, `SELECT COUNT(*), SUM(quantity_delta), MIN(quantity_after) FROM stock_movements WHERE product_id = $1`, p.ID).
		Scan(&n, &sum, &minAfter); err != nil {
		t.Fatal(err)
	}
	if n != 31 || sum != 0 || minAfter != 0 {
		t.Fatalf("history: rows=%d sum=%d min_after=%d", n, sum, minAfter)
	}
	// quantity_after is a strictly decreasing sequence 29..0 for the ships: no two ships saw the same level.
	var distinct int64
	_ = st.Pool.QueryRow(ctx, `SELECT COUNT(DISTINCT quantity_after) FROM stock_movements WHERE product_id = $1 AND kind = 'ship'`, p.ID).Scan(&distinct)
	if distinct != 30 {
		t.Fatalf("distinct quantity_after = %d", distinct)
	}
}

// TestConcurrentMixedQuantities ships random-sized orders concurrently in two warehouses.
func TestConcurrentMixedQuantities(t *testing.T) {
	st, _ := testdb.Fresh(t, "inv_store_mixed", 20)
	p := mustProduct(t, st, "MIX-1", 0)
	w1, w2 := mustWarehouse(t, st, "W-1"), mustWarehouse(t, st, "W-2")
	for _, w := range []int64{w1.ID, w2.ID} {
		if _, _, err := move(st, p.ID, w, inventory.Receive, 100); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	shipped := map[int64]int64{}
	for i := range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := []int64{w1.ID, w2.ID}[i%2]
			qty := int32(i%7 + 1)
			if _, _, err := move(st, p.ID, w, inventory.Ship, qty); err == nil {
				mu.Lock()
				shipped[w] += int64(qty)
				mu.Unlock()
			} else if !errors.Is(err, inventory.ErrInsufficientStock) {
				t.Errorf("unexpected: %v", err)
			}
		}()
	}
	wg.Wait()
	levels, _, _ := st.GetStock(ctx, p.ID)
	for _, l := range levels {
		if l.Quantity < 0 || int64(l.Quantity) != 100-shipped[l.WarehouseID] {
			t.Errorf("warehouse %d: level %d, shipped %d", l.WarehouseID, l.Quantity, shipped[l.WarehouseID])
		}
	}
}

func TestSeedDemoDataOnlyOnce(t *testing.T) {
	st, _ := testdb.Fresh(t, "inv_store_seed", 5)
	for range 2 {
		if err := store.SeedDemoData(ctx, st, testdb.Quiet); err != nil {
			t.Fatal(err)
		}
	}
	stats, _ := st.Stats(ctx)
	if stats.Products != 7 || stats.Warehouses != 2 || stats.LowStockProducts == 0 {
		t.Fatalf("seed stats: %+v", stats)
	}
}
