// Package service is the application layer shared by the REST and gRPC transports: it validates
// input with the inventory rules, calls the store and records domain metrics.
package service

import (
	"context"
	"errors"
	"strings"

	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/inventory"
	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/metrics"
	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/store"
)

// Service implements every inventory operation once.
type Service struct {
	Store   *store.Store
	Metrics *metrics.Metrics
}

// CreateProduct validates and inserts a product.
func (s *Service) CreateProduct(ctx context.Context, in inventory.ProductInput) (inventory.Product, error) {
	in, err := in.Normalize()
	if err != nil {
		return inventory.Product{}, err
	}
	return s.Store.CreateProduct(ctx, in)
}

// GetProduct loads a product by numeric id or SKU.
func (s *Service) GetProduct(ctx context.Context, idOrSKU string) (inventory.Product, error) {
	if id, ok := parseID(idOrSKU); ok {
		p, err := s.Store.GetProduct(ctx, id)
		if !errors.Is(err, inventory.ErrNotFound) {
			return p, err
		}
		// An all-digit SKU is still a valid SKU.
	}
	if strings.TrimSpace(idOrSKU) == "" {
		return inventory.Product{}, inventory.Invalid("id", "is required")
	}
	return s.Store.GetProductBySKU(ctx, idOrSKU)
}

// GetProductByID loads a product by id.
func (s *Service) GetProductByID(ctx context.Context, id int64) (inventory.Product, error) {
	if id <= 0 {
		return inventory.Product{}, inventory.Invalid("id", "must be a positive integer")
	}
	return s.Store.GetProduct(ctx, id)
}

func parseID(s string) (int64, bool) {
	var n int64
	if s == "" || len(s) > 18 {
		return 0, false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, false
		}
		n = n*10 + int64(r-'0')
	}
	return n, n > 0
}

// ListProductsParams are the list filters as the transports receive them.
type ListProductsParams struct {
	Limit    int
	Cursor   string
	Query    string
	Currency string
	LowOnly  bool
}

// ListProducts returns a page and the opaque cursor of the next one ("" = last page).
func (s *Service) ListProducts(ctx context.Context, p ListProductsParams) ([]inventory.Product, string, error) {
	limit, err := inventory.PageSize(p.Limit)
	if err != nil {
		return nil, "", err
	}
	after, err := inventory.DecodeCursor(p.Cursor)
	if err != nil {
		return nil, "", err
	}
	f := store.ProductFilter{Limit: limit, AfterID: after, Query: strings.TrimSpace(p.Query), LowOnly: p.LowOnly}
	if len(f.Query) > 120 {
		return nil, "", inventory.Invalid("q", "must be at most 120 characters")
	}
	if p.Currency != "" {
		cur, ok := inventory.NormalizeCurrency(p.Currency)
		if !ok {
			return nil, "", inventory.Invalid("currency", "must be a supported ISO 4217 code")
		}
		f.Currency = cur
	}
	items, next, err := s.Store.ListProducts(ctx, f)
	return items, inventory.EncodeCursor(next), err
}

// UpdateProduct applies a validated patch with optimistic concurrency.
func (s *Service) UpdateProduct(ctx context.Context, id int64, patch inventory.ProductPatch) (inventory.Product, error) {
	if id <= 0 {
		return inventory.Product{}, inventory.Invalid("id", "must be a positive integer")
	}
	patch, err := patch.Normalize()
	if err != nil {
		return inventory.Product{}, err
	}
	return s.Store.UpdateProduct(ctx, id, patch)
}

// DeleteProduct removes a product without stock.
func (s *Service) DeleteProduct(ctx context.Context, id int64, version int32) error {
	if id <= 0 {
		return inventory.Invalid("id", "must be a positive integer")
	}
	if version < 1 {
		return inventory.Invalid("version", "is required (the version you read)")
	}
	return s.Store.DeleteProduct(ctx, id, version)
}

// CreateWarehouse validates and inserts a warehouse.
func (s *Service) CreateWarehouse(ctx context.Context, in inventory.WarehouseInput) (inventory.Warehouse, error) {
	in, err := in.Normalize()
	if err != nil {
		return inventory.Warehouse{}, err
	}
	return s.Store.CreateWarehouse(ctx, in)
}

// ListWarehouses lists every warehouse.
func (s *Service) ListWarehouses(ctx context.Context) ([]inventory.Warehouse, error) {
	return s.Store.ListWarehouses(ctx)
}

// GetStock returns per-warehouse levels and the total of a product.
func (s *Service) GetStock(ctx context.Context, productID int64) ([]inventory.StockLevel, int64, error) {
	if productID <= 0 {
		return nil, 0, inventory.Invalid("product_id", "must be a positive integer")
	}
	return s.Store.GetStock(ctx, productID)
}

// RecordMovement validates and applies a movement; api is "rest" or "grpc" (metrics label).
func (s *Service) RecordMovement(ctx context.Context, in inventory.MovementInput, actor, api string) (inventory.Movement, inventory.StockLevel, error) {
	in, delta, err := in.Normalize()
	if err != nil {
		s.Metrics.Rejected.WithLabelValues("invalid").Inc()
		return inventory.Movement{}, inventory.StockLevel{}, err
	}
	m, lvl, err := s.Store.RecordMovement(ctx, in, delta, actor)
	switch {
	case err == nil:
		s.Metrics.Movements.WithLabelValues(string(in.Kind), api).Inc()
		units := float64(delta)
		if units < 0 {
			units = -units
		}
		s.Metrics.MovementUnits.WithLabelValues(string(in.Kind)).Add(units)
	case errors.Is(err, inventory.ErrInsufficientStock):
		s.Metrics.Rejected.WithLabelValues("insufficient_stock").Inc()
	case errors.Is(err, inventory.ErrNotFound):
		s.Metrics.Rejected.WithLabelValues("not_found").Inc()
	}
	return m, lvl, err
}

// ListMovementsParams are the movement list filters.
type ListMovementsParams struct {
	Limit       int
	Cursor      string
	ProductID   int64
	WarehouseID int64
	Kind        string
}

// ListMovements returns a page, newest first, and the next cursor.
func (s *Service) ListMovements(ctx context.Context, p ListMovementsParams) ([]inventory.Movement, string, error) {
	limit, err := inventory.PageSize(p.Limit)
	if err != nil {
		return nil, "", err
	}
	before, err := inventory.DecodeCursor(p.Cursor)
	if err != nil {
		return nil, "", err
	}
	if p.ProductID < 0 || p.WarehouseID < 0 {
		return nil, "", inventory.Invalid("product_id", "ids must be positive")
	}
	f := store.MovementFilter{Limit: limit, BeforeID: before, ProductID: p.ProductID, WarehouseID: p.WarehouseID}
	if p.Kind != "" {
		k, ok := inventory.ParseMovementKind(p.Kind)
		if !ok {
			return nil, "", inventory.Invalid("kind", "must be receive, ship or adjust")
		}
		f.Kind = k
	}
	items, next, err := s.Store.ListMovements(ctx, f)
	return items, inventory.EncodeCursor(next), err
}

// LowStock lists products at or below their threshold.
func (s *Service) LowStock(ctx context.Context) ([]inventory.LowStockItem, error) {
	return s.Store.LowStock(ctx)
}
