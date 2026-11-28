// Package server wires Gin (REST, UI, /health, /metrics) and gRPC onto one http.Server that speaks
// HTTP/1.1, HTTP/2 over TLS and unencrypted HTTP/2 (h2c), switching on the request's protocol and
// content type.
package server

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"google.golang.org/grpc"

	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/metrics"
	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/restapi"
	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/store"
	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/web"
)

// Deps are the parts the server mounts.
type Deps struct {
	Store   *store.Store
	REST    restapi.Deps
	UI      *web.UI
	GRPC    *grpc.Server
	Metrics *metrics.Metrics
	Log     *slog.Logger
}

func init() { gin.SetMode(gin.ReleaseMode) }

// IsGRPC reports whether r is a gRPC call (HTTP/2 with an application/grpc content type).
func IsGRPC(r *http.Request) bool {
	return r.ProtoMajor == 2 && strings.HasPrefix(r.Header.Get("Content-Type"), "application/grpc")
}

// Handler returns the root handler: gRPC calls go to the gRPC server, everything else to Gin.
func Handler(d Deps) http.Handler {
	engine := gin.New()
	engine.HandleMethodNotAllowed = true
	engine.ContextWithFallback = true
	_ = engine.SetTrustedProxies(nil)
	engine.Use(observe(d), recoverer(d.Log), d.UI.SecurityHeaders())

	engine.GET("/health", health(d.Store))
	engine.GET("/metrics", gin.WrapH(promhttp.HandlerFor(d.Metrics.Registry, promhttp.HandlerOpts{})))
	restapi.Register(engine, d.REST)
	d.UI.Register(engine)
	engine.NoRoute(func(c *gin.Context) {
		if strings.HasPrefix(c.Request.URL.Path, "/api/") {
			c.JSON(http.StatusNotFound, gin.H{"error": gin.H{"code": "not_found", "message": "no such endpoint"}})
			return
		}
		d.UI.NotFound(c)
	})
	engine.NoMethod(func(c *gin.Context) {
		c.JSON(http.StatusMethodNotAllowed, gin.H{"error": gin.H{"code": "method_not_allowed", "message": "method not allowed"}})
	})

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if IsGRPC(r) {
			d.GRPC.ServeHTTP(w, r)
			return
		}
		engine.ServeHTTP(w, r)
	})
}

// NewHTTPServer builds the single-port server. There is no WriteTimeout because gRPC and SSE
// streams are long-lived; ReadHeaderTimeout and IdleTimeout still bound slow or idle clients.
func NewHTTPServer(addr string, h http.Handler, log *slog.Logger) *http.Server {
	var protocols http.Protocols
	protocols.SetHTTP1(true)
	protocols.SetHTTP2(true)
	protocols.SetUnencryptedHTTP2(true) // h2c with prior knowledge, which is what gRPC clients send
	return &http.Server{
		Addr:              addr,
		Handler:           h,
		Protocols:         &protocols,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
		HTTP2:             &http.HTTP2Config{MaxConcurrentStreams: 250, PingTimeout: 15 * time.Second, SendPingTimeout: 60 * time.Second},
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
}

func health(st *store.Store) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
		defer cancel()
		if err := st.Ping(ctx); err != nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"status": "error", "checks": gin.H{"db": "error"}})
			return
		}
		c.JSON(http.StatusOK, gin.H{"status": "ok", "checks": gin.H{"db": "ok"}})
	}
}

// observe logs one JSON line per HTTP request and records the route metrics. Query strings and
// headers are not logged, so API keys never reach the logs.
func observe(d Deps) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()
		route := c.FullPath()
		if route == "" {
			route = "unmatched"
		}
		status := c.Writer.Status()
		elapsed := time.Since(start)
		d.Metrics.HTTPRequests.WithLabelValues(c.Request.Method, route, strconv.Itoa(status)).Inc()
		d.Metrics.HTTPDuration.WithLabelValues(c.Request.Method, route).Observe(elapsed.Seconds())
		level := slog.LevelInfo
		if status >= 500 {
			level = slog.LevelError
		}
		attrs := []slog.Attr{
			slog.String("method", c.Request.Method),
			slog.String("path", c.Request.URL.Path),
			slog.String("route", route),
			slog.Int("status", status),
			slog.Float64("duration_ms", float64(elapsed.Microseconds())/1000),
			slog.Int("bytes", max(c.Writer.Size(), 0)),
			slog.String("proto", c.Request.Proto),
		}
		if a := c.GetString("actor"); a != "" {
			attrs = append(attrs, slog.String("actor", a))
		}
		d.Log.LogAttrs(c.Request.Context(), level, "request", attrs...)
	}
}

func recoverer(log *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			if r := recover(); r != nil {
				log.Error("panic", "method", c.Request.Method, "path", c.Request.URL.Path, "error", fmt.Sprint(r), "stack", string(debug.Stack()))
				if !c.Writer.Written() {
					c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": gin.H{"code": "internal", "message": "internal error"}})
				} else {
					c.Abort()
				}
			}
		}()
		c.Next()
	}
}
