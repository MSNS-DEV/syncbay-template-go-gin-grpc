//go:build integration

package lowstock_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/inventory"
	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/lowstock"
	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/store"
	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/testdb"
)

func next(t *testing.T, sub *lowstock.Sub) lowstock.Event {
	t.Helper()
	select {
	case ev, ok := <-sub.C:
		if !ok {
			t.Fatal("subscription closed")
		}
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("no event within 5s")
	}
	return lowstock.Event{}
}

func quiet(t *testing.T, sub *lowstock.Sub, d time.Duration) {
	t.Helper()
	select {
	case ev := <-sub.C:
		t.Fatalf("unexpected event %+v", ev)
	case <-time.After(d):
	}
}

func move(t *testing.T, st *store.Store, p, w int64, k inventory.MovementKind, q int32) error {
	t.Helper()
	in, delta, err := inventory.MovementInput{ProductID: p, WarehouseID: w, Kind: k, Quantity: q}.Normalize()
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = st.RecordMovement(context.Background(), in, delta, "test")
	return err
}

func TestHubStreamsNotifyUpdates(t *testing.T) {
	st, _ := testdb.Fresh(t, "inv_hub", 5)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// One product is low before the hub starts: it must be in the snapshot.
	pre, _ := st.CreateProduct(ctx, inventory.ProductInput{SKU: "PRE-1", Name: "Pre", Currency: "USD", LowStockThreshold: 2})
	w, _ := st.CreateWarehouse(ctx, inventory.WarehouseInput{Code: "W-1", Name: "Main"})

	hub := lowstock.New(st, testdb.Quiet)
	go hub.Run(ctx)
	sub, snap, err := hub.Subscribe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	if len(snap) != 1 || snap[0].ProductID != pre.ID {
		t.Fatalf("snapshot: %+v", snap)
	}
	if hub.Subscribers() != 1 {
		t.Fatalf("subscribers = %d", hub.Subscribers())
	}

	// A new product with a threshold and no stock is low right away (INSERT trigger).
	p, err := st.CreateProduct(ctx, inventory.ProductInput{SKU: "NEW-1", Name: "New", Currency: "USD", LowStockThreshold: 5})
	if err != nil {
		t.Fatal(err)
	}
	if ev := next(t, sub); ev.Type != lowstock.Low || ev.Item.ProductID != p.ID || ev.Item.OnHand != 0 {
		t.Fatalf("after create: %+v", ev)
	}
	if err := move(t, st, p.ID, w.ID, inventory.Receive, 10); err != nil {
		t.Fatal(err)
	}
	if ev := next(t, sub); ev.Type != lowstock.Recovered || ev.Item.OnHand != 10 {
		t.Fatalf("after receive: %+v", ev)
	}
	// Above the threshold and still above after a small ship: nothing to report.
	if err := move(t, st, p.ID, w.ID, inventory.Ship, 2); err != nil {
		t.Fatal(err)
	}
	quiet(t, sub, 300*time.Millisecond)
	if err := move(t, st, p.ID, w.ID, inventory.Ship, 4); err != nil {
		t.Fatal(err)
	}
	if ev := next(t, sub); ev.Type != lowstock.Low || ev.Item.OnHand != 4 || ev.Item.Threshold != 5 {
		t.Fatalf("after ship to 4: %+v", ev)
	}
	// A refused movement rolls back, so NOTIFY is never delivered.
	if err := move(t, st, p.ID, w.ID, inventory.Ship, 100); err == nil {
		t.Fatal("oversell allowed")
	}
	quiet(t, sub, 300*time.Millisecond)
	// Lowering the threshold below the stock recovers it (UPDATE trigger).
	two := int32(2)
	if _, err := st.UpdateProduct(ctx, p.ID, inventory.ProductPatch{Version: 1, LowStockThreshold: &two}); err != nil {
		t.Fatal(err)
	}
	if ev := next(t, sub); ev.Type != lowstock.Recovered || ev.Item.Threshold != 2 {
		t.Fatalf("after threshold change: %+v", ev)
	}
	// Deleting a low product recovers it (DELETE trigger).
	if err := st.DeleteProduct(ctx, pre.ID, 1); err != nil {
		t.Fatal(err)
	}
	if ev := next(t, sub); ev.Type != lowstock.Recovered || ev.Item.ProductID != pre.ID || ev.Item.SKU != "PRE-1" {
		t.Fatalf("after delete: %+v", ev)
	}
}

func TestHubResyncsAfterConnectionLoss(t *testing.T) {
	st, _ := testdb.Fresh(t, "inv_hub_reconnect", 5)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w, _ := st.CreateWarehouse(ctx, inventory.WarehouseInput{Code: "W-1", Name: "Main"})
	p, _ := st.CreateProduct(ctx, inventory.ProductInput{SKU: "RC-1", Name: "Reconnect", Currency: "USD", LowStockThreshold: 3})

	hub := lowstock.New(st, testdb.Quiet)
	go hub.Run(ctx)
	sub, snap, err := hub.Subscribe(ctx)
	if err != nil || len(snap) != 1 {
		t.Fatalf("%v %+v", err, snap)
	}
	defer sub.Close()

	// Kill the LISTEN backend, then change stock while the hub is reconnecting.
	var killed int
	if err := st.Pool.QueryRow(ctx, `SELECT COUNT(pg_terminate_backend(pid)) FROM pg_stat_activity
		WHERE datname = current_database() AND query ILIKE 'LISTEN%'`).Scan(&killed); err != nil || killed != 1 {
		t.Fatalf("terminate listener: %d %v", killed, err)
	}
	if err := move(t, st, p.ID, w.ID, inventory.Receive, 50); err != nil {
		t.Fatal(err)
	}
	// Either the notification (if LISTEN was back in time) or the resync diff reports the recovery.
	if ev := next(t, sub); ev.Type != lowstock.Recovered || ev.Item.ProductID != p.ID {
		t.Fatalf("after reconnect: %+v", ev)
	}
}

func TestHubCapsSubscribers(t *testing.T) {
	st, _ := testdb.Fresh(t, "inv_hub_cap", 5)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hub := lowstock.New(st, testdb.Quiet)
	hub.MaxSubscribers = 2
	go hub.Run(ctx)
	a, _, err := hub.Subscribe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	b, _, err := hub.Subscribe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if _, _, err := hub.Subscribe(ctx); !errors.Is(err, lowstock.ErrTooManySubscribers) {
		t.Fatalf("third subscriber: got %v, want ErrTooManySubscribers", err)
	}
	a.Close() // a slot frees up
	c, _, err := hub.Subscribe(ctx)
	if err != nil {
		t.Fatalf("after close: %v", err)
	}
	c.Close()
}

func TestHubCloseEndsSubscriptions(t *testing.T) {
	st, _ := testdb.Fresh(t, "inv_hub_close", 5)
	ctx, cancel := context.WithCancel(context.Background())
	hub := lowstock.New(st, testdb.Quiet)
	go hub.Run(ctx)
	sub, _, err := hub.Subscribe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case _, ok := <-sub.C:
		if ok {
			t.Fatal("event instead of close")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("subscription not closed on shutdown")
	}
	<-hub.Done()
	if _, _, err := hub.Subscribe(context.Background()); err != lowstock.ErrClosed {
		t.Fatalf("subscribe after close: %v", err)
	}
}
