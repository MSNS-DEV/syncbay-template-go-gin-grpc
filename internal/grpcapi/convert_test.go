package grpcapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/MSNS-DEV/syncbay-template-go-gin-grpc/gen/inventory/v1"
	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/inventory"
)

func TestToStatus(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	cases := map[error]codes.Code{
		inventory.Invalid("sku", "bad"):                                   codes.InvalidArgument,
		&inventory.InsufficientStockError{Available: 1, Requested: 2}:     codes.FailedPrecondition,
		fmt.Errorf("x: %w", inventory.ErrHasStock):                        codes.FailedPrecondition,
		fmt.Errorf("product 1: %w", inventory.ErrNotFound):                codes.NotFound,
		inventory.ErrAlreadyExists:                                        codes.AlreadyExists,
		inventory.ErrVersionConflict:                                      codes.Aborted,
		context.Canceled:                                                  codes.Canceled,
		errors.New("connection refused to 10.0.0.1 with password secret"): codes.Internal,
	}
	for err, want := range cases {
		got := status.Convert(toStatus(context.Background(), log, err))
		if got.Code() != want {
			t.Errorf("%v: got %v, want %v", err, got.Code(), want)
		}
		if want == codes.Internal && got.Message() != "internal error" {
			t.Errorf("internal error leaks detail: %q", got.Message())
		}
	}
	if toStatus(context.Background(), log, nil) != nil {
		t.Error("nil error mapped")
	}
}

func TestWriteMethods(t *testing.T) {
	if !IsWriteMethod(pb.InventoryService_RecordMovement_FullMethodName) || IsWriteMethod(pb.InventoryService_GetStock_FullMethodName) ||
		IsWriteMethod(pb.InventoryService_LowStock_FullMethodName) {
		t.Error("write method set is wrong")
	}
}

func TestKindRoundTrip(t *testing.T) {
	for _, k := range []inventory.MovementKind{inventory.Receive, inventory.Ship, inventory.Adjust} {
		if kindFromPB(kindToPB[k]) != k {
			t.Errorf("%s does not round-trip", k)
		}
	}
	if kindFromPB(pb.MovementKind_MOVEMENT_KIND_UNSPECIFIED) != "" {
		t.Error("unspecified mapped to a kind")
	}
}
