package grpcapi

import (
	"context"
	"errors"
	"log/slog"
	"runtime/debug"
	"strconv"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	pb "github.com/MSNS-DEV/syncbay-template-go-gin-grpc/gen/inventory/v1"
	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/auth"
)

// writeMethods need an API key; every other method is open.
var writeMethods = map[string]bool{
	pb.InventoryService_CreateProduct_FullMethodName:   true,
	pb.InventoryService_UpdateProduct_FullMethodName:   true,
	pb.InventoryService_DeleteProduct_FullMethodName:   true,
	pb.InventoryService_CreateWarehouse_FullMethodName: true,
	pb.InventoryService_RecordMovement_FullMethodName:  true,
}

// IsWriteMethod reports whether a full method name needs an API key.
func IsWriteMethod(fullMethod string) bool { return writeMethods[fullMethod] }

// callInfo is set by the outermost (observing) interceptor so the auth interceptor inside it can
// report the API key label back for the log line.
type callInfo struct{ actor string }

type callKey struct{}

func withCallInfo(ctx context.Context) context.Context {
	return context.WithValue(ctx, callKey{}, &callInfo{})
}

func actorFrom(ctx context.Context) string {
	if ci, ok := ctx.Value(callKey{}).(*callInfo); ok {
		return ci.actor
	}
	return ""
}

// keyFromMetadata reads `authorization: Bearer <key>` or `x-api-key: <key>`.
func keyFromMetadata(ctx context.Context) string {
	md, _ := metadata.FromIncomingContext(ctx)
	if v := md.Get("authorization"); len(v) > 0 {
		if k := auth.BearerToken(v[0]); k != "" {
			return k
		}
	}
	if v := md.Get("x-api-key"); len(v) > 0 {
		return v[0]
	}
	return ""
}

func authorize(ctx context.Context, d Deps, fullMethod string) (context.Context, error) {
	if !writeMethods[fullMethod] {
		return ctx, nil
	}
	label, err := d.Guard.Authorize(keyFromMetadata(ctx))
	var rl *auth.RateLimitError
	switch {
	case err == nil:
		ci, ok := ctx.Value(callKey{}).(*callInfo)
		if !ok {
			ci = &callInfo{}
			ctx = context.WithValue(ctx, callKey{}, ci)
		}
		ci.actor = label
		return ctx, nil
	case errors.As(err, &rl):
		d.Metrics.AuthFailures.WithLabelValues("rate_limited").Inc()
		_ = grpc.SetHeader(ctx, metadata.Pairs("retry-after", strconv.Itoa(int(rl.RetryAfter.Seconds())+1)))
		return ctx, status.Error(codes.ResourceExhausted, err.Error())
	case errors.Is(err, auth.ErrMissingKey):
		d.Metrics.AuthFailures.WithLabelValues("missing_key").Inc()
		return ctx, status.Error(codes.Unauthenticated, "an API key is required for writes (metadata authorization: Bearer <key>, or x-api-key)")
	default:
		d.Metrics.AuthFailures.WithLabelValues("invalid_key").Inc()
		return ctx, status.Error(codes.Unauthenticated, "invalid API key")
	}
}

func authUnary(d Deps) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		ctx, err := authorize(ctx, d, info.FullMethod)
		if err != nil {
			return nil, err
		}
		return handler(ctx, req)
	}
}

type ctxStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (s ctxStream) Context() context.Context { return s.ctx }

func authStream(d Deps) grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		ctx, err := authorize(ss.Context(), d, info.FullMethod)
		if err != nil {
			return err
		}
		return handler(srv, ctxStream{ss, ctx})
	}
}

func observe(d Deps, ctx context.Context, method string, start time.Time, err error, stream bool) {
	code := status.Code(err)
	elapsed := time.Since(start)
	d.Metrics.GRPCRequests.WithLabelValues(method, code.String()).Inc()
	d.Metrics.GRPCDuration.WithLabelValues(method).Observe(elapsed.Seconds())
	level := slog.LevelInfo
	if code == codes.Internal || code == codes.Unknown {
		level = slog.LevelError
	}
	d.Log.Log(ctx, level, "grpc", "method", method, "code", code.String(), "duration_ms",
		float64(elapsed.Microseconds())/1000, "stream", stream, "actor", actorFrom(ctx))
}

func observeUnary(d Deps) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		start := time.Now()
		ctx = withCallInfo(ctx)
		resp, err := handler(ctx, req)
		observe(d, ctx, info.FullMethod, start, err, false)
		return resp, err
	}
}

func observeStream(d Deps) grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		start := time.Now()
		ctx := withCallInfo(ss.Context())
		err := handler(srv, ctxStream{ss, ctx})
		observe(d, ctx, info.FullMethod, start, err, true)
		return err
	}
}

func recoverUnary(log *slog.Logger) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp any, err error) {
		defer func() {
			if r := recover(); r != nil {
				log.ErrorContext(ctx, "grpc panic", "method", info.FullMethod, "panic", r, "stack", string(debug.Stack()))
				err = status.Error(codes.Internal, "internal error")
			}
		}()
		return handler(ctx, req)
	}
}

func recoverStream(log *slog.Logger) grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) (err error) {
		defer func() {
			if r := recover(); r != nil {
				log.Error("grpc panic", "method", info.FullMethod, "panic", r, "stack", string(debug.Stack()))
				err = status.Error(codes.Internal, "internal error")
			}
		}()
		return handler(srv, ss)
	}
}
