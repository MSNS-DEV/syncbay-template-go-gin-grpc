package grpcapi

import (
	"context"
	"errors"
	"log/slog"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	pb "github.com/MSNS-DEV/syncbay-template-go-gin-grpc/gen/inventory/v1"
	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/inventory"
	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/lowstock"
)

func productPB(p inventory.Product) *pb.Product {
	return &pb.Product{
		Id: p.ID, Sku: p.SKU, Name: p.Name, Description: p.Description,
		Price:             &pb.Money{AmountMinor: p.PriceMinor, Currency: p.Currency},
		LowStockThreshold: p.LowStockThreshold, OnHand: p.OnHand, Version: p.Version,
		CreatedAt: timestamppb.New(p.CreatedAt), UpdatedAt: timestamppb.New(p.UpdatedAt),
	}
}

func warehousePB(w inventory.Warehouse) *pb.Warehouse {
	return &pb.Warehouse{Id: w.ID, Code: w.Code, Name: w.Name, CreatedAt: timestamppb.New(w.CreatedAt)}
}

func levelPB(l inventory.StockLevel) *pb.StockLevel {
	return &pb.StockLevel{ProductId: l.ProductID, WarehouseId: l.WarehouseID, WarehouseCode: l.WarehouseCode,
		WarehouseName: l.WarehouseName, Quantity: l.Quantity, UpdatedAt: timestamppb.New(l.UpdatedAt)}
}

var kindToPB = map[inventory.MovementKind]pb.MovementKind{
	inventory.Receive: pb.MovementKind_MOVEMENT_KIND_RECEIVE,
	inventory.Ship:    pb.MovementKind_MOVEMENT_KIND_SHIP,
	inventory.Adjust:  pb.MovementKind_MOVEMENT_KIND_ADJUST,
}

func kindFromPB(k pb.MovementKind) inventory.MovementKind {
	for dk, pk := range kindToPB {
		if pk == k {
			return dk
		}
	}
	return ""
}

func movementPB(m inventory.Movement) *pb.Movement {
	return &pb.Movement{Id: m.ID, ProductId: m.ProductID, WarehouseId: m.WarehouseID, Kind: kindToPB[m.Kind],
		QuantityDelta: m.QuantityDelta, QuantityAfter: m.QuantityAfter, Reference: m.Reference, Note: m.Note,
		Actor: m.Actor, CreatedAt: timestamppb.New(m.CreatedAt)}
}

func lowItemPB(it inventory.LowStockItem) *pb.LowStockItem {
	return &pb.LowStockItem{ProductId: it.ProductID, Sku: it.SKU, Name: it.Name, OnHand: it.OnHand, Threshold: it.Threshold}
}

var eventTypePB = map[lowstock.EventType]pb.LowStockResponse_Type{
	lowstock.Snapshot:  pb.LowStockResponse_TYPE_SNAPSHOT,
	lowstock.Synced:    pb.LowStockResponse_TYPE_SYNCED,
	lowstock.Low:       pb.LowStockResponse_TYPE_LOW,
	lowstock.Recovered: pb.LowStockResponse_TYPE_RECOVERED,
}

// toStatus maps domain errors to gRPC status codes. Unknown errors become INTERNAL without detail.
func toStatus(ctx context.Context, log *slog.Logger, err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	var ve *inventory.ValidationError
	var ise *inventory.InsufficientStockError
	switch {
	case errors.As(err, &ve):
		st := status.New(codes.InvalidArgument, ve.Error())
		br := &errdetails.BadRequest{}
		for _, f := range ve.Fields {
			br.FieldViolations = append(br.FieldViolations, &errdetails.BadRequest_FieldViolation{Field: f.Field, Description: f.Message})
		}
		if withDetails, derr := st.WithDetails(br); derr == nil {
			st = withDetails
		}
		return st.Err()
	case errors.As(err, &ise):
		st := status.New(codes.FailedPrecondition, ise.Error())
		pf := &errdetails.PreconditionFailure{Violations: []*errdetails.PreconditionFailure_Violation{{
			Type: "INSUFFICIENT_STOCK", Subject: "stock_level", Description: ise.Error(),
		}}}
		if withDetails, derr := st.WithDetails(pf); derr == nil {
			st = withDetails
		}
		return st.Err()
	case errors.Is(err, inventory.ErrHasStock):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, inventory.ErrNotFound):
		return status.Error(codes.NotFound, err.Error())
	case errors.Is(err, inventory.ErrAlreadyExists):
		return status.Error(codes.AlreadyExists, err.Error())
	case errors.Is(err, inventory.ErrVersionConflict):
		return status.Error(codes.Aborted, err.Error())
	case errors.Is(err, context.Canceled):
		return status.Error(codes.Canceled, "request cancelled")
	case errors.Is(err, context.DeadlineExceeded):
		return status.Error(codes.DeadlineExceeded, "deadline exceeded")
	case errors.Is(err, lowstock.ErrClosed):
		return status.Error(codes.Unavailable, err.Error())
	case errors.Is(err, lowstock.ErrTooManySubscribers):
		return status.Error(codes.ResourceExhausted, err.Error())
	}
	log.ErrorContext(ctx, "grpc internal error", "error", err.Error())
	return status.Error(codes.Internal, "internal error")
}
