// Package restapi is the JSON REST API under /api/v1, built on Gin. It calls the same service
// layer as the gRPC API, so validation, status codes and side effects match.
package restapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/auth"
	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/inventory"
	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/lowstock"
	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/metrics"
	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/service"
)

// Deps are what the REST layer needs.
type Deps struct {
	Service *service.Service
	Hub     *lowstock.Hub
	Guard   *auth.Guard
	Metrics *metrics.Metrics
	Log     *slog.Logger
	// Shutdown is closed when the server starts shutting down, to end open SSE streams.
	Shutdown <-chan struct{}
}

type api struct{ d Deps }

const actorKey = "actor"

// MaxBodyBytes caps JSON request bodies.
const MaxBodyBytes = 64 << 10

// Register mounts every /api/v1 route.
func Register(r gin.IRouter, d Deps) {
	a := &api{d: d}
	v1 := r.Group("/api/v1")
	write := a.requireKey()

	v1.GET("/products", a.listProducts)
	v1.POST("/products", write, a.createProduct)
	v1.GET("/products/:id", a.getProduct)
	v1.PATCH("/products/:id", write, a.updateProduct)
	v1.DELETE("/products/:id", write, a.deleteProduct)
	v1.GET("/products/:id/stock", a.getStock)

	v1.GET("/warehouses", a.listWarehouses)
	v1.POST("/warehouses", write, a.createWarehouse)

	v1.GET("/movements", a.listMovements)
	v1.POST("/movements", write, a.recordMovement)

	v1.GET("/low-stock", a.lowStock)
	v1.GET("/low-stock/stream", a.lowStockStream)
}

// requireKey checks the Bearer API key and the per-key write rate limit.
func (a *api) requireKey() gin.HandlerFunc {
	return func(c *gin.Context) {
		label, err := a.d.Guard.Authorize(auth.BearerToken(c.GetHeader("Authorization")))
		var rl *auth.RateLimitError
		switch {
		case err == nil:
			c.Set(actorKey, label)
			c.Next()
			return
		case errors.As(err, &rl):
			a.d.Metrics.AuthFailures.WithLabelValues("rate_limited").Inc()
			c.Header("Retry-After", strconv.Itoa(int(rl.RetryAfter.Seconds())+1))
			abort(c, http.StatusTooManyRequests, "rate_limited", err.Error(), nil)
		case errors.Is(err, auth.ErrMissingKey):
			a.d.Metrics.AuthFailures.WithLabelValues("missing_key").Inc()
			c.Header("WWW-Authenticate", `Bearer realm="inventory"`)
			abort(c, http.StatusUnauthorized, "unauthorized", err.Error(), nil)
		default:
			a.d.Metrics.AuthFailures.WithLabelValues("invalid_key").Inc()
			c.Header("WWW-Authenticate", `Bearer realm="inventory", error="invalid_token"`)
			abort(c, http.StatusUnauthorized, "unauthorized", "invalid API key", nil)
		}
	}
}

type errorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Details any    `json:"details,omitempty"`
}

func abort(c *gin.Context, status int, code, msg string, details any) {
	c.AbortWithStatusJSON(status, gin.H{"error": errorBody{Code: code, Message: msg, Details: details}})
}

// fail maps a domain error to an HTTP status and JSON error body.
func (a *api) fail(c *gin.Context, err error) {
	var ve *inventory.ValidationError
	var ise *inventory.InsufficientStockError
	switch {
	case errors.As(err, &ve):
		abort(c, http.StatusBadRequest, "validation_failed", ve.Error(), gin.H{"fields": ve.Fields})
	case errors.As(err, &ise):
		abort(c, http.StatusConflict, "insufficient_stock", ise.Error(), gin.H{"available": ise.Available, "requested": ise.Requested})
	case errors.Is(err, inventory.ErrHasStock):
		abort(c, http.StatusConflict, "has_stock", err.Error(), nil)
	case errors.Is(err, inventory.ErrVersionConflict):
		abort(c, http.StatusConflict, "version_conflict", err.Error(), nil)
	case errors.Is(err, inventory.ErrAlreadyExists):
		abort(c, http.StatusConflict, "already_exists", err.Error(), nil)
	case errors.Is(err, inventory.ErrNotFound):
		abort(c, http.StatusNotFound, "not_found", err.Error(), nil)
	default:
		if c.Request.Context().Err() != nil {
			c.Abort()
			return
		}
		a.d.Log.ErrorContext(c.Request.Context(), "rest internal error", "path", c.FullPath(), "error", err.Error())
		abort(c, http.StatusInternalServerError, "internal", "internal error", nil)
	}
}

// bindJSON decodes a size-limited body with unknown fields rejected.
func bindJSON(c *gin.Context, dst any) error {
	if ct := c.ContentType(); ct != "application/json" {
		return inventory.Invalid("content-type", "must be application/json")
	}
	dec := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, MaxBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		var mbe *http.MaxBytesError
		var ute *json.UnmarshalTypeError
		switch {
		case errors.As(err, &mbe):
			return inventory.Invalid("body", fmt.Sprintf("must be at most %d bytes", MaxBodyBytes))
		case errors.As(err, &ute):
			return inventory.Invalid(ute.Field, "must be a "+ute.Type.String())
		case errors.Is(err, io.EOF):
			return inventory.Invalid("body", "is required")
		default:
			return inventory.Invalid("body", "is not valid JSON: "+err.Error())
		}
	}
	if dec.More() {
		return inventory.Invalid("body", "must contain one JSON object")
	}
	return nil
}

func pathID(c *gin.Context) (int64, error) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		return 0, inventory.Invalid("id", "must be a positive integer")
	}
	return id, nil
}

func queryInt(c *gin.Context, key string) (int64, error) {
	raw := c.Query(key)
	if raw == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, inventory.Invalid(key, "must be an integer")
	}
	return n, nil
}

func queryBool(c *gin.Context, key string) (bool, error) {
	switch c.Query(key) {
	case "", "false", "0":
		return false, nil
	case "true", "1":
		return true, nil
	}
	return false, inventory.Invalid(key, "must be true or false")
}

type productBody struct {
	SKU               string `json:"sku"`
	Name              string `json:"name"`
	Description       string `json:"description"`
	PriceMinor        int64  `json:"price_minor"`
	Currency          string `json:"currency"`
	LowStockThreshold int32  `json:"low_stock_threshold"`
}

func (a *api) createProduct(c *gin.Context) {
	var b productBody
	if err := bindJSON(c, &b); err != nil {
		a.fail(c, err)
		return
	}
	p, err := a.d.Service.CreateProduct(c.Request.Context(), inventory.ProductInput(b))
	if err != nil {
		a.fail(c, err)
		return
	}
	c.Header("Location", "/api/v1/products/"+strconv.FormatInt(p.ID, 10))
	c.JSON(http.StatusCreated, p)
}

func (a *api) getProduct(c *gin.Context) {
	p, err := a.d.Service.GetProduct(c.Request.Context(), c.Param("id"))
	if err != nil {
		a.fail(c, err)
		return
	}
	c.Header("ETag", `"`+strconv.Itoa(int(p.Version))+`"`)
	c.JSON(http.StatusOK, p)
}

type listResponse[T any] struct {
	Data       []T    `json:"data"`
	NextCursor string `json:"next_cursor"`
}

func (a *api) listProducts(c *gin.Context) {
	limit, err := queryInt(c, "limit")
	if err != nil {
		a.fail(c, err)
		return
	}
	low, err := queryBool(c, "low_stock")
	if err != nil {
		a.fail(c, err)
		return
	}
	items, next, err := a.d.Service.ListProducts(c.Request.Context(), service.ListProductsParams{
		Limit: int(limit), Cursor: c.Query("cursor"), Query: c.Query("q"), Currency: c.Query("currency"), LowOnly: low})
	if err != nil {
		a.fail(c, err)
		return
	}
	if items == nil {
		items = []inventory.Product{}
	}
	c.JSON(http.StatusOK, listResponse[inventory.Product]{Data: items, NextCursor: next})
}

type patchBody struct {
	Version           int32   `json:"version"`
	Name              *string `json:"name"`
	Description       *string `json:"description"`
	PriceMinor        *int64  `json:"price_minor"`
	Currency          *string `json:"currency"`
	LowStockThreshold *int32  `json:"low_stock_threshold"`
}

func (a *api) updateProduct(c *gin.Context) {
	id, err := pathID(c)
	if err != nil {
		a.fail(c, err)
		return
	}
	var b patchBody
	if err := bindJSON(c, &b); err != nil {
		a.fail(c, err)
		return
	}
	p, err := a.d.Service.UpdateProduct(c.Request.Context(), id, inventory.ProductPatch(b))
	if err != nil {
		a.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, p)
}

func (a *api) deleteProduct(c *gin.Context) {
	id, err := pathID(c)
	if err != nil {
		a.fail(c, err)
		return
	}
	v, err := queryInt(c, "version")
	if err != nil || v > 1<<31-1 {
		a.fail(c, inventory.Invalid("version", "must be an integer"))
		return
	}
	if err := a.d.Service.DeleteProduct(c.Request.Context(), id, int32(v)); err != nil {
		a.fail(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func (a *api) getStock(c *gin.Context) {
	id, err := pathID(c)
	if err != nil {
		a.fail(c, err)
		return
	}
	levels, total, err := a.d.Service.GetStock(c.Request.Context(), id)
	if err != nil {
		a.fail(c, err)
		return
	}
	if levels == nil {
		levels = []inventory.StockLevel{}
	}
	c.JSON(http.StatusOK, gin.H{"product_id": id, "on_hand": total, "levels": levels})
}

func (a *api) listWarehouses(c *gin.Context) {
	ws, err := a.d.Service.ListWarehouses(c.Request.Context())
	if err != nil {
		a.fail(c, err)
		return
	}
	if ws == nil {
		ws = []inventory.Warehouse{}
	}
	c.JSON(http.StatusOK, gin.H{"data": ws})
}

func (a *api) createWarehouse(c *gin.Context) {
	var b struct {
		Code string `json:"code"`
		Name string `json:"name"`
	}
	if err := bindJSON(c, &b); err != nil {
		a.fail(c, err)
		return
	}
	w, err := a.d.Service.CreateWarehouse(c.Request.Context(), inventory.WarehouseInput{Code: b.Code, Name: b.Name})
	if err != nil {
		a.fail(c, err)
		return
	}
	c.JSON(http.StatusCreated, w)
}

type movementBody struct {
	ProductID   int64  `json:"product_id"`
	WarehouseID int64  `json:"warehouse_id"`
	Kind        string `json:"kind"`
	Quantity    int32  `json:"quantity"`
	Reference   string `json:"reference"`
	Note        string `json:"note"`
}

func (a *api) recordMovement(c *gin.Context) {
	var b movementBody
	if err := bindJSON(c, &b); err != nil {
		a.d.Metrics.Rejected.WithLabelValues("invalid").Inc()
		a.fail(c, err)
		return
	}
	kind, _ := inventory.ParseMovementKind(b.Kind)
	m, lvl, err := a.d.Service.RecordMovement(c.Request.Context(), inventory.MovementInput{
		ProductID: b.ProductID, WarehouseID: b.WarehouseID, Kind: kind, Quantity: b.Quantity, Reference: b.Reference, Note: b.Note,
	}, c.GetString(actorKey), "rest")
	if err != nil {
		a.fail(c, err)
		return
	}
	c.JSON(http.StatusCreated, gin.H{"movement": m, "level": lvl})
}

func (a *api) listMovements(c *gin.Context) {
	var p service.ListMovementsParams
	var err error
	var limit int64
	if limit, err = queryInt(c, "limit"); err == nil {
		if p.ProductID, err = queryInt(c, "product_id"); err == nil {
			p.WarehouseID, err = queryInt(c, "warehouse_id")
		}
	}
	if err != nil {
		a.fail(c, err)
		return
	}
	p.Limit, p.Cursor, p.Kind = int(limit), c.Query("cursor"), c.Query("kind")
	items, next, err := a.d.Service.ListMovements(c.Request.Context(), p)
	if err != nil {
		a.fail(c, err)
		return
	}
	if items == nil {
		items = []inventory.Movement{}
	}
	c.JSON(http.StatusOK, listResponse[inventory.Movement]{Data: items, NextCursor: next})
}

func (a *api) lowStock(c *gin.Context) {
	items, err := a.d.Service.LowStock(c.Request.Context())
	if err != nil {
		a.fail(c, err)
		return
	}
	if items == nil {
		items = []inventory.LowStockItem{}
	}
	c.JSON(http.StatusOK, gin.H{"data": items})
}

// SSEHeartbeat keeps idle proxies from closing the low-stock stream.
var SSEHeartbeat = 25 * time.Second

// lowStockStream sends the same events as the LowStock gRPC stream as Server-Sent Events.
func (a *api) lowStockStream(c *gin.Context) {
	ctx := c.Request.Context()
	sub, snapshot, err := a.d.Hub.Subscribe(ctx)
	if err != nil {
		if errors.Is(err, lowstock.ErrClosed) {
			abort(c, http.StatusServiceUnavailable, "unavailable", err.Error(), nil)
			return
		}
		if errors.Is(err, lowstock.ErrTooManySubscribers) {
			c.Header("Retry-After", "30")
			abort(c, http.StatusServiceUnavailable, "too_many_streams", err.Error(), nil)
			return
		}
		c.Abort()
		return
	}
	defer sub.Close()
	h := c.Writer.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	c.Status(http.StatusOK)
	w := c.Writer
	send := func(ev lowstock.Event) bool {
		data := []byte("{}")
		if ev.Type != lowstock.Synced {
			data, _ = json.Marshal(ev.Item)
		}
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, data); err != nil {
			return false
		}
		w.Flush()
		return true
	}
	_, _ = io.WriteString(w, "retry: 3000\n\n")
	for _, it := range snapshot {
		if !send(lowstock.Event{Type: lowstock.Snapshot, Item: it}) {
			return
		}
	}
	if !send(lowstock.Event{Type: lowstock.Synced}) {
		return
	}
	tick := time.NewTicker(SSEHeartbeat)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-a.d.Shutdown:
			return
		case <-tick.C:
			if _, err := io.WriteString(w, ": keep-alive\n\n"); err != nil {
				return
			}
			w.Flush()
		case ev, ok := <-sub.C:
			if !ok || !send(ev) {
				return
			}
		}
	}
}
