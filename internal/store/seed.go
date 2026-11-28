package store

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/inventory"
)

// SeedDemoData fills an empty database with two warehouses, a few products and their stock history.
// It does nothing when any product or warehouse exists.
func SeedDemoData(ctx context.Context, s *Store, log *slog.Logger) error {
	var n int64
	if err := s.Pool.QueryRow(ctx, `SELECT (SELECT COUNT(*) FROM products) + (SELECT COUNT(*) FROM warehouses)`).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	warehouses := []inventory.WarehouseInput{{Code: "BER-1", Name: "Berlin fulfilment centre"}, {Code: "NYC-1", Name: "New York fulfilment centre"}}
	wIDs := make([]int64, len(warehouses))
	for i, w := range warehouses {
		created, err := s.CreateWarehouse(ctx, w)
		if err != nil {
			return err
		}
		wIDs[i] = created.ID
	}
	type stock struct {
		receive [2]int32
		ship    [2]int32
	}
	products := []struct {
		in inventory.ProductInput
		st stock
	}{
		{inventory.ProductInput{SKU: "KB-ERGO-01", Name: "Split ergonomic keyboard", Description: "Tented split keyboard with hot-swap switches.", PriceMinor: 18900, Currency: "EUR", LowStockThreshold: 10}, stock{[2]int32{40, 25}, [2]int32{12, 4}}},
		{inventory.ProductInput{SKU: "MS-VERT-02", Name: "Vertical mouse", Description: "Wireless vertical mouse, 6 buttons.", PriceMinor: 5900, Currency: "EUR", LowStockThreshold: 15}, stock{[2]int32{10, 8}, [2]int32{4, 6}}},
		{inventory.ProductInput{SKU: "MON-27-4K", Name: "27\" 4K monitor", Description: "IPS panel, USB-C 90 W power delivery.", PriceMinor: 42900, Currency: "USD", LowStockThreshold: 5}, stock{[2]int32{6, 12}, [2]int32{2, 3}}},
		{inventory.ProductInput{SKU: "DOCK-TB4", Name: "Thunderbolt 4 dock", Description: "11 ports, dual display.", PriceMinor: 27900, Currency: "USD", LowStockThreshold: 8}, stock{[2]int32{5, 4}, [2]int32{3, 2}}},
		{inventory.ProductInput{SKU: "CBL-USBC-2M", Name: "USB-C cable 2 m", Description: "240 W braided cable.", PriceMinor: 1500, Currency: "USD", LowStockThreshold: 50}, stock{[2]int32{300, 200}, [2]int32{40, 25}}},
		{inventory.ProductInput{SKU: "LMP-DESK-01", Name: "Desk lamp", Description: "Asymmetric light bar for monitors.", PriceMinor: 6900, Currency: "GBP", LowStockThreshold: 0}, stock{[2]int32{20, 0}, [2]int32{5, 0}}},
		{inventory.ProductInput{SKU: "HDST-ANC", Name: "Noise-cancelling headset", Description: "Over-ear, boom microphone.", PriceMinor: 2990000, Currency: "JPY", LowStockThreshold: 6}, stock{[2]int32{3, 2}, [2]int32{1, 0}}},
	}
	for _, p := range products {
		created, err := s.CreateProduct(ctx, p.in)
		if err != nil {
			return fmt.Errorf("seed %s: %w", p.in.SKU, err)
		}
		for w := range wIDs {
			moves := []inventory.MovementInput{
				{Kind: inventory.Receive, Quantity: p.st.receive[w], Reference: "PO-1001"},
				{Kind: inventory.Ship, Quantity: p.st.ship[w], Reference: "SO-2001"},
			}
			for _, m := range moves {
				if m.Quantity == 0 {
					continue
				}
				m.ProductID, m.WarehouseID = created.ID, wIDs[w]
				in, delta, err := m.Normalize()
				if err != nil {
					return err
				}
				if _, _, err := s.RecordMovement(ctx, in, delta, "seed"); err != nil {
					return fmt.Errorf("seed movement %s: %w", p.in.SKU, err)
				}
			}
		}
	}
	log.Info("demo data seeded", "products", len(products), "warehouses", len(warehouses))
	return nil
}
