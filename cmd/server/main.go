// Command server runs the Go Gin + gRPC inventory service: REST, gRPC, the web UI, /health and
// /metrics on one port.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/app"
	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/config"
	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/store"
)

func main() {
	healthcheck := flag.Bool("healthcheck", false, "GET http://127.0.0.1:$PORT/health and exit 0 when it answers 200 (for Docker HEALTHCHECK)")
	flag.Parse()
	if *healthcheck {
		os.Exit(probe())
	}
	if err := run(); err != nil {
		slog.Error("fatal", "error", err.Error())
		os.Exit(1)
	}
}

// probe is the health check for the scratch image, which has no shell or wget.
func probe() int {
	port := os.Getenv("PORT")
	if _, err := strconv.Atoi(port); err != nil {
		port = "8080"
	}
	client := http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get("http://" + net.JoinHostPort("127.0.0.1", port) + "/health")
	if err != nil {
		fmt.Fprintln(os.Stderr, "healthcheck:", err)
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, "healthcheck: status", resp.StatusCode)
		return 1
	}
	return 0
}

func run() error {
	cfg, err := config.FromEnv()
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevel}))
	slog.SetDefault(log)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	startCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	pool, err := connectWithRetry(startCtx, cfg, log)
	if err != nil {
		return err
	}
	defer pool.Close()
	st := &store.Store{Pool: pool}
	if err := store.Migrate(startCtx, pool, log); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	if cfg.SeedDemoData {
		if err := store.SeedDemoData(startCtx, st, log); err != nil {
			return fmt.Errorf("seed demo data: %w", err)
		}
	}

	a, err := app.New(cfg, st, log)
	if err != nil {
		return err
	}
	l, err := net.Listen("tcp", a.HTTP.Addr)
	if err != nil {
		return err
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- a.Serve(l) }()
	log.Info("listening", "addr", a.HTTP.Addr, "protocols", "http/1.1, h2, h2c (gRPC)", "api_keys", len(cfg.APIKeys), "grpc_reflection", cfg.GRPCReflection)

	select {
	case err := <-serveErr:
		return fmt.Errorf("serve: %w", err)
	case <-ctx.Done():
	}
	stop()
	log.Info("shutting down")
	shutCtx, cancelShut := context.WithTimeout(context.Background(), time.Duration(cfg.ShutdownGraceSecond)*time.Second)
	defer cancelShut()
	if err := a.Shutdown(shutCtx); err != nil {
		log.Error("shutdown incomplete", "error", err.Error())
	}
	if err := <-serveErr; err != nil {
		log.Error("serve", "error", err.Error())
	}
	pool.Close()
	log.Info("stopped")
	return nil
}

// connectWithRetry waits for the database to accept connections (it may still be starting).
func connectWithRetry(ctx context.Context, cfg config.Config, log *slog.Logger) (*pgxpool.Pool, error) {
	pool, err := store.Connect(ctx, cfg.DatabaseURL, cfg.DBMaxConns)
	if err != nil {
		return nil, err
	}
	st := &store.Store{Pool: pool}
	for attempt := 1; ; attempt++ {
		pingCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		err := st.Ping(pingCtx)
		cancel()
		if err == nil {
			return pool, nil
		}
		if errors.Is(ctx.Err(), context.Canceled) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			pool.Close()
			return nil, fmt.Errorf("database not reachable: %w", err)
		}
		log.Warn("database not ready, retrying", "attempt", attempt, "error", err.Error())
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}
