// Package app assembles the service (store, low-stock hub, REST, UI, gRPC) on one http.Server and
// owns the start/stop order. cmd/server and the integration tests both use it.
package app

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"sync"

	"google.golang.org/grpc"
	"google.golang.org/grpc/health"

	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/auth"
	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/config"
	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/grpcapi"
	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/lowstock"
	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/metrics"
	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/restapi"
	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/server"
	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/service"
	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/store"
	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/web"
)

// App is a fully wired, not yet serving, instance.
type App struct {
	Store   *store.Store
	Hub     *lowstock.Hub
	Guard   *auth.Guard
	Metrics *metrics.Metrics
	GRPC    *grpc.Server
	Health  *health.Server
	HTTP    *http.Server
	log     *slog.Logger

	hubCancel context.CancelFunc
	hubDone   chan struct{}
	shutdown  chan struct{}
	stopOnce  sync.Once
}

// New wires every component around an open, migrated store and starts the low-stock listener.
func New(cfg config.Config, st *store.Store, log *slog.Logger) (*App, error) {
	a := &App{Store: st, log: log, shutdown: make(chan struct{}), hubDone: make(chan struct{})}
	a.Hub = lowstock.New(st, log)
	a.Guard = auth.NewGuard(cfg.APIKeys, cfg.WriteRatePerMinute)
	a.Metrics = metrics.New(st.Stats, a.Hub.Subscribers, log)
	svc := &service.Service{Store: st, Metrics: a.Metrics}
	ui, err := web.New(cfg, svc, log)
	if err != nil {
		return nil, err
	}
	a.GRPC, a.Health = grpcapi.New(grpcapi.Deps{Service: svc, Hub: a.Hub, Guard: a.Guard, Metrics: a.Metrics, Log: log, Reflection: cfg.GRPCReflection})
	h := server.Handler(server.Deps{
		Store:   st,
		REST:    restapi.Deps{Service: svc, Hub: a.Hub, Guard: a.Guard, Metrics: a.Metrics, Log: log, Shutdown: a.shutdown},
		UI:      ui,
		GRPC:    a.GRPC,
		Metrics: a.Metrics,
		Log:     log,
	})
	a.HTTP = server.NewHTTPServer(net.JoinHostPort("", strconv.Itoa(cfg.Port)), h, log)

	hubCtx, cancel := context.WithCancel(context.Background())
	a.hubCancel = cancel
	go func() {
		defer close(a.hubDone)
		a.Hub.Run(hubCtx)
	}()
	return a, nil
}

// Serve accepts connections on l until Shutdown; it returns nil after a clean shutdown.
func (a *App) Serve(l net.Listener) error {
	err := a.HTTP.Serve(l)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Shutdown stops in an order that lets in-flight work finish:
//  1. gRPC health reports NOT_SERVING;
//  2. long-lived streams (gRPC LowStock, SSE) are told to end, and the LISTEN goroutine stops;
//  3. the HTTP server stops accepting and waits for in-flight REST and gRPC calls (HTTP/2 GOAWAY);
//  4. the gRPC server is stopped gracefully (its handlers have already returned).
//
// The caller closes the database pool afterwards.
func (a *App) Shutdown(ctx context.Context) error {
	var err error
	a.stopOnce.Do(func() {
		a.Health.Shutdown()
		close(a.shutdown)
		a.hubCancel()
		select {
		case <-a.hubDone:
		case <-ctx.Done():
		}
		err = a.HTTP.Shutdown(ctx)
		stopped := make(chan struct{})
		go func() {
			a.GRPC.GracefulStop()
			close(stopped)
		}()
		select {
		case <-stopped:
		case <-ctx.Done():
			a.GRPC.Stop()
		}
	})
	return err
}

// WaitHubReady blocks until the low-stock hub has its first snapshot (tests and readiness).
func (a *App) WaitHubReady(ctx context.Context) error {
	sub, _, err := a.Hub.Subscribe(ctx)
	if err != nil {
		return err
	}
	sub.Close()
	return nil
}
