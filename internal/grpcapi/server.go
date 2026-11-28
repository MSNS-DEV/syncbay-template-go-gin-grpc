// Package grpcapi implements inventory.v1.InventoryService plus the interceptors for API-key auth,
// logging, metrics and panic recovery, and builds the *grpc.Server with health and reflection.
package grpcapi

import (
	"context"
	"log/slog"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/reflection"
	"google.golang.org/grpc/status"

	pb "github.com/MSNS-DEV/syncbay-template-go-gin-grpc/gen/inventory/v1"
	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/auth"
	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/inventory"
	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/lowstock"
	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/metrics"
	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/service"
)

// Deps are what the gRPC layer needs.
type Deps struct {
	Service    *service.Service
	Hub        *lowstock.Hub
	Guard      *auth.Guard
	Metrics    *metrics.Metrics
	Log        *slog.Logger
	Reflection bool
}

// Server is the InventoryService implementation.
type Server struct {
	pb.UnimplementedInventoryServiceServer
	d Deps
}

// New builds the gRPC server with every service registered. The returned health server is
// SERVING; flip it to NOT_SERVING on shutdown.
func New(d Deps) (*grpc.Server, *health.Server) {
	gs := grpc.NewServer(
		grpc.ChainUnaryInterceptor(recoverUnary(d.Log), observeUnary(d), authUnary(d)),
		grpc.ChainStreamInterceptor(recoverStream(d.Log), observeStream(d), authStream(d)),
		grpc.MaxRecvMsgSize(1<<20),
	)
	pb.RegisterInventoryServiceServer(gs, &Server{d: d})
	hs := health.NewServer()
	hs.SetServingStatus("", healthpb.HealthCheckResponse_SERVING)
	hs.SetServingStatus(pb.InventoryService_ServiceDesc.ServiceName, healthpb.HealthCheckResponse_SERVING)
	healthpb.RegisterHealthServer(gs, hs)
	if d.Reflection {
		reflection.Register(gs)
	}
	return gs, hs
}

func (s *Server) err(ctx context.Context, err error) error { return toStatus(ctx, s.d.Log, err) }

// CreateProduct implements InventoryService.
func (s *Server) CreateProduct(ctx context.Context, r *pb.CreateProductRequest) (*pb.CreateProductResponse, error) {
	in := inventory.ProductInput{SKU: r.GetSku(), Name: r.GetName(), Description: r.GetDescription(),
		PriceMinor: r.GetPrice().GetAmountMinor(), Currency: r.GetPrice().GetCurrency(), LowStockThreshold: r.GetLowStockThreshold()}
	p, err := s.d.Service.CreateProduct(ctx, in)
	if err != nil {
		return nil, s.err(ctx, err)
	}
	return &pb.CreateProductResponse{Product: productPB(p)}, nil
}

// GetProduct implements InventoryService.
func (s *Server) GetProduct(ctx context.Context, r *pb.GetProductRequest) (*pb.GetProductResponse, error) {
	var p inventory.Product
	var err error
	switch k := r.GetKey().(type) {
	case *pb.GetProductRequest_Id:
		p, err = s.d.Service.GetProductByID(ctx, k.Id)
	case *pb.GetProductRequest_Sku:
		if strings.TrimSpace(k.Sku) == "" {
			return nil, s.err(ctx, inventory.Invalid("sku", "is required"))
		}
		p, err = s.d.Service.Store.GetProductBySKU(ctx, k.Sku)
	default:
		return nil, s.err(ctx, inventory.Invalid("key", "set id or sku"))
	}
	if err != nil {
		return nil, s.err(ctx, err)
	}
	return &pb.GetProductResponse{Product: productPB(p)}, nil
}

// ListProducts implements InventoryService.
func (s *Server) ListProducts(ctx context.Context, r *pb.ListProductsRequest) (*pb.ListProductsResponse, error) {
	items, next, err := s.d.Service.ListProducts(ctx, service.ListProductsParams{Limit: int(r.GetLimit()), Cursor: r.GetCursor(),
		Query: r.GetQuery(), Currency: r.GetCurrency(), LowOnly: r.GetLowStockOnly()})
	if err != nil {
		return nil, s.err(ctx, err)
	}
	out := &pb.ListProductsResponse{NextCursor: next}
	for _, p := range items {
		out.Products = append(out.Products, productPB(p))
	}
	return out, nil
}

// UpdateProduct implements InventoryService.
func (s *Server) UpdateProduct(ctx context.Context, r *pb.UpdateProductRequest) (*pb.UpdateProductResponse, error) {
	patch := inventory.ProductPatch{Version: r.GetVersion(), Name: r.Name, Description: r.Description, LowStockThreshold: r.LowStockThreshold}
	if r.GetPrice() != nil {
		amount, cur := r.GetPrice().GetAmountMinor(), r.GetPrice().GetCurrency()
		patch.PriceMinor, patch.Currency = &amount, &cur
	}
	p, err := s.d.Service.UpdateProduct(ctx, r.GetId(), patch)
	if err != nil {
		return nil, s.err(ctx, err)
	}
	return &pb.UpdateProductResponse{Product: productPB(p)}, nil
}

// DeleteProduct implements InventoryService.
func (s *Server) DeleteProduct(ctx context.Context, r *pb.DeleteProductRequest) (*pb.DeleteProductResponse, error) {
	if err := s.d.Service.DeleteProduct(ctx, r.GetId(), r.GetVersion()); err != nil {
		return nil, s.err(ctx, err)
	}
	return &pb.DeleteProductResponse{}, nil
}

// CreateWarehouse implements InventoryService.
func (s *Server) CreateWarehouse(ctx context.Context, r *pb.CreateWarehouseRequest) (*pb.CreateWarehouseResponse, error) {
	w, err := s.d.Service.CreateWarehouse(ctx, inventory.WarehouseInput{Code: r.GetCode(), Name: r.GetName()})
	if err != nil {
		return nil, s.err(ctx, err)
	}
	return &pb.CreateWarehouseResponse{Warehouse: warehousePB(w)}, nil
}

// ListWarehouses implements InventoryService.
func (s *Server) ListWarehouses(ctx context.Context, _ *pb.ListWarehousesRequest) (*pb.ListWarehousesResponse, error) {
	ws, err := s.d.Service.ListWarehouses(ctx)
	if err != nil {
		return nil, s.err(ctx, err)
	}
	out := &pb.ListWarehousesResponse{}
	for _, w := range ws {
		out.Warehouses = append(out.Warehouses, warehousePB(w))
	}
	return out, nil
}

// GetStock implements InventoryService.
func (s *Server) GetStock(ctx context.Context, r *pb.GetStockRequest) (*pb.GetStockResponse, error) {
	levels, total, err := s.d.Service.GetStock(ctx, r.GetProductId())
	if err != nil {
		return nil, s.err(ctx, err)
	}
	out := &pb.GetStockResponse{OnHand: total}
	for _, l := range levels {
		out.Levels = append(out.Levels, levelPB(l))
	}
	return out, nil
}

// RecordMovement implements InventoryService.
func (s *Server) RecordMovement(ctx context.Context, r *pb.RecordMovementRequest) (*pb.RecordMovementResponse, error) {
	in := inventory.MovementInput{ProductID: r.GetProductId(), WarehouseID: r.GetWarehouseId(), Kind: kindFromPB(r.GetKind()),
		Quantity: r.GetQuantity(), Reference: r.GetReference(), Note: r.GetNote()}
	m, lvl, err := s.d.Service.RecordMovement(ctx, in, actorFrom(ctx), "grpc")
	if err != nil {
		return nil, s.err(ctx, err)
	}
	return &pb.RecordMovementResponse{Movement: movementPB(m), Level: levelPB(lvl)}, nil
}

// ListMovements implements InventoryService.
func (s *Server) ListMovements(ctx context.Context, r *pb.ListMovementsRequest) (*pb.ListMovementsResponse, error) {
	p := service.ListMovementsParams{Limit: int(r.GetLimit()), Cursor: r.GetCursor(), ProductID: r.GetProductId(), WarehouseID: r.GetWarehouseId()}
	if r.GetKind() != pb.MovementKind_MOVEMENT_KIND_UNSPECIFIED {
		k := kindFromPB(r.GetKind())
		if k == "" {
			return nil, s.err(ctx, inventory.Invalid("kind", "unknown movement kind"))
		}
		p.Kind = string(k)
	}
	items, next, err := s.d.Service.ListMovements(ctx, p)
	if err != nil {
		return nil, s.err(ctx, err)
	}
	out := &pb.ListMovementsResponse{NextCursor: next}
	for _, m := range items {
		out.Movements = append(out.Movements, movementPB(m))
	}
	return out, nil
}

// ListLowStock implements InventoryService.
func (s *Server) ListLowStock(ctx context.Context, _ *pb.ListLowStockRequest) (*pb.ListLowStockResponse, error) {
	items, err := s.d.Service.LowStock(ctx)
	if err != nil {
		return nil, s.err(ctx, err)
	}
	out := &pb.ListLowStockResponse{}
	for _, it := range items {
		out.Items = append(out.Items, lowItemPB(it))
	}
	return out, nil
}

// LowStock streams the snapshot, a SYNCED marker, then updates until the client goes away or the
// server shuts down (then the stream ends with UNAVAILABLE so clients reconnect elsewhere).
func (s *Server) LowStock(_ *pb.LowStockRequest, stream grpc.ServerStreamingServer[pb.LowStockResponse]) error {
	ctx := stream.Context()
	sub, snapshot, err := s.d.Hub.Subscribe(ctx)
	if err != nil {
		return s.err(ctx, err)
	}
	defer sub.Close()
	for _, it := range snapshot {
		if err := stream.Send(&pb.LowStockResponse{Type: pb.LowStockResponse_TYPE_SNAPSHOT, Item: lowItemPB(it)}); err != nil {
			return err
		}
	}
	if err := stream.Send(&pb.LowStockResponse{Type: pb.LowStockResponse_TYPE_SYNCED}); err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return status.FromContextError(ctx.Err()).Err()
		case ev, ok := <-sub.C:
			if !ok {
				if sub.Lagged() {
					return status.Error(codes.ResourceExhausted, "stream consumer too slow; reconnect to resync")
				}
				return status.Error(codes.Unavailable, "server shutting down; reconnect")
			}
			if err := stream.Send(&pb.LowStockResponse{Type: eventTypePB[ev.Type], Item: lowItemPB(ev.Item)}); err != nil {
				return err
			}
		}
	}
}
