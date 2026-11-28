//go:build integration

package app_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	reflectionpb "google.golang.org/grpc/reflection/grpc_reflection_v1"
	"google.golang.org/grpc/status"

	pb "github.com/MSNS-DEV/syncbay-template-go-gin-grpc/gen/inventory/v1"
	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/app"
	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/config"
	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/testdb"
)

const apiKey = "integration-key-0123456789"

type env struct {
	base string
	addr string
	app  *app.App
	rpc  pb.InventoryServiceClient
	conn *grpc.ClientConn
}

func start(t *testing.T, dbName string, ratePerMin int) *env {
	t.Helper()
	st, _ := testdb.Fresh(t, dbName, 8)
	cfg, err := config.Load(func(k string) (string, bool) {
		v, ok := map[string]string{
			"DATABASE_URL": "postgres://unused", "API_KEYS": "ci:" + apiKey,
			"WRITE_RATE_LIMIT_PER_MINUTE": itoa(ratePerMin), "BRAND_NAME": "Acme Stock",
		}[k]
		return v, ok
	})
	if err != nil {
		t.Fatal(err)
	}
	a, err := app.New(cfg, st, testdb.Quiet)
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = a.Serve(l) }()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := a.WaitHubReady(ctx); err != nil {
		t.Fatal(err)
	}
	// A real gRPC client over plain-text HTTP/2 (h2c) to the same port as REST.
	conn, err := grpc.NewClient(l.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	e := &env{base: "http://" + l.Addr().String(), addr: l.Addr().String(), app: a, rpc: pb.NewInventoryServiceClient(conn), conn: conn}
	t.Cleanup(func() {
		_ = conn.Close()
		sctx, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		_ = a.Shutdown(sctx)
	})
	return e
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func withKey(ctx context.Context) context.Context {
	return metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+apiKey)
}

func (e *env) do(t *testing.T, method, path, key string, body any) (int, map[string]any, http.Header) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, e.base+path, rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return res.StatusCode, out, res.Header
}

func errCode(m map[string]any) string {
	e, _ := m["error"].(map[string]any)
	s, _ := e["code"].(string)
	return s
}

func TestRESTFlow(t *testing.T) {
	e := start(t, "inv_app_rest", 1000)

	code, body, h := e.do(t, "GET", "/health", "", nil)
	if code != 200 || body["status"] != "ok" || h.Get("Cache-Control") != "no-store" {
		t.Fatalf("health: %d %v", code, body)
	}

	product := map[string]any{"sku": "rest-1", "name": "REST widget", "price_minor": 1250, "currency": "eur", "low_stock_threshold": 5}
	if code, body, h = e.do(t, "POST", "/api/v1/products", "", product); code != 401 || errCode(body) != "unauthorized" || h.Get("WWW-Authenticate") == "" {
		t.Fatalf("no key: %d %v", code, body)
	}
	if code, _, _ = e.do(t, "POST", "/api/v1/products", "wrong-key-0123456789", product); code != 401 {
		t.Fatalf("wrong key: %d", code)
	}
	code, body, h = e.do(t, "POST", "/api/v1/products", apiKey, product)
	if code != 201 || body["sku"] != "REST-1" || body["currency"] != "EUR" || h.Get("Location") == "" {
		t.Fatalf("create: %d %v", code, body)
	}
	pid := int64(body["id"].(float64))
	if code, body, _ = e.do(t, "POST", "/api/v1/products", apiKey, product); code != 409 || errCode(body) != "already_exists" {
		t.Fatalf("duplicate: %d %v", code, body)
	}

	code, body, _ = e.do(t, "POST", "/api/v1/products", apiKey, map[string]any{"sku": "x", "name": "", "price_minor": -5, "currency": "ZZZ"})
	if code != 400 || errCode(body) != "validation_failed" {
		t.Fatalf("validation: %d %v", code, body)
	}
	fields := body["error"].(map[string]any)["details"].(map[string]any)["fields"].([]any)
	if len(fields) != 4 {
		t.Fatalf("fields: %v", fields)
	}
	if code, body, _ = e.do(t, "POST", "/api/v1/products", apiKey, map[string]any{"sku": "OK-1", "name": "n", "currency": "USD", "price_minor": 1.5}); code != 400 {
		t.Fatalf("float money accepted: %d %v", code, body)
	}
	if code, _, _ = e.do(t, "POST", "/api/v1/products", apiKey, map[string]any{"sku": "OK-1", "name": "n", "currency": "USD", "admin": true}); code != 400 {
		t.Fatalf("unknown field accepted: %d", code)
	}

	code, body, _ = e.do(t, "POST", "/api/v1/warehouses", apiKey, map[string]any{"code": "ber-1", "name": "Berlin"})
	if code != 201 || body["code"] != "BER-1" {
		t.Fatalf("warehouse: %d %v", code, body)
	}
	wid := int64(body["id"].(float64))

	mv := func(kind string, qty int) (int, map[string]any) {
		c, b, _ := e.do(t, "POST", "/api/v1/movements", apiKey, map[string]any{"product_id": pid, "warehouse_id": wid, "kind": kind, "quantity": qty, "reference": "PO-1"})
		return c, b
	}
	if code, body = mv("receive", 8); code != 201 || body["level"].(map[string]any)["quantity"].(float64) != 8 {
		t.Fatalf("receive: %d %v", code, body)
	}
	if code, body = mv("ship", 9); code != 409 || errCode(body) != "insufficient_stock" {
		t.Fatalf("oversell: %d %v", code, body)
	}
	if d := body["error"].(map[string]any)["details"].(map[string]any); d["available"].(float64) != 8 || d["requested"].(float64) != 9 {
		t.Fatalf("details: %v", d)
	}
	if code, body = mv("teleport", 1); code != 400 {
		t.Fatalf("bad kind: %d %v", code, body)
	}
	if code, body = mv("ship", 3); code != 201 {
		t.Fatalf("ship: %d %v", code, body)
	}
	if m := body["movement"].(map[string]any); m["actor"] != "ci" || m["quantity_delta"].(float64) != -3 {
		t.Fatalf("movement: %v", m)
	}

	code, body, _ = e.do(t, "GET", "/api/v1/products/REST-1", "", nil)
	if code != 200 || body["on_hand"].(float64) != 5 {
		t.Fatalf("by sku: %d %v", code, body)
	}
	code, body, _ = e.do(t, "GET", "/api/v1/products/"+itoa(int(pid))+"/stock", "", nil)
	if code != 200 || body["on_hand"].(float64) != 5 || len(body["levels"].([]any)) != 1 {
		t.Fatalf("stock: %d %v", code, body)
	}
	code, body, _ = e.do(t, "GET", "/api/v1/low-stock", "", nil)
	if code != 200 || len(body["data"].([]any)) != 1 {
		t.Fatalf("low stock: %d %v", code, body)
	}
	code, body, _ = e.do(t, "GET", "/api/v1/movements?product_id="+itoa(int(pid))+"&limit=1", "", nil)
	if code != 200 || len(body["data"].([]any)) != 1 || body["next_cursor"] == "" {
		t.Fatalf("movements page: %d %v", code, body)
	}
	cur := body["next_cursor"].(string)
	if code, body, _ = e.do(t, "GET", "/api/v1/movements?product_id="+itoa(int(pid))+"&cursor="+cur, "", nil); code != 200 || len(body["data"].([]any)) != 1 || body["next_cursor"] != "" {
		t.Fatalf("movements page 2: %d %v", code, body)
	}
	if code, _, _ = e.do(t, "GET", "/api/v1/products?cursor=bogus", "", nil); code != 400 {
		t.Fatalf("bad cursor: %d", code)
	}
	if code, _, _ = e.do(t, "GET", "/api/v1/products?limit=500", "", nil); code != 400 {
		t.Fatalf("limit 500: %d", code)
	}

	if code, body, _ = e.do(t, "PATCH", "/api/v1/products/"+itoa(int(pid)), apiKey, map[string]any{"version": 1, "name": "Renamed"}); code != 200 || body["version"].(float64) != 2 {
		t.Fatalf("patch: %d %v", code, body)
	}
	if code, body, _ = e.do(t, "PATCH", "/api/v1/products/"+itoa(int(pid)), apiKey, map[string]any{"version": 1, "name": "Stale"}); code != 409 || errCode(body) != "version_conflict" {
		t.Fatalf("stale patch: %d %v", code, body)
	}
	if code, body, _ = e.do(t, "DELETE", "/api/v1/products/"+itoa(int(pid))+"?version=2", apiKey, nil); code != 409 || errCode(body) != "has_stock" {
		t.Fatalf("delete with stock: %d %v", code, body)
	}
	if code, _, _ = e.do(t, "GET", "/api/v1/nope", "", nil); code != 404 {
		t.Fatalf("unknown api route: %d", code)
	}

	// UI pages render with the brand and security headers.
	res, err := http.Get(e.base + "/")
	if err != nil {
		t.Fatal(err)
	}
	page, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 || !strings.Contains(string(page), "Acme Stock") || !strings.Contains(string(page), "REST-1") {
		t.Fatalf("home: %d", res.StatusCode)
	}
	if csp := res.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'none'") || res.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("headers: %v", res.Header)
	}
	res, _ = http.Get(e.base + "/products/" + itoa(int(pid)))
	page, _ = io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 || !strings.Contains(string(page), "Renamed") || !strings.Contains(string(page), "BER-1") {
		t.Fatalf("product page: %d", res.StatusCode)
	}
	res, _ = http.Get(e.base + "/products/999999")
	res.Body.Close()
	if res.StatusCode != 404 {
		t.Fatalf("missing product page: %d", res.StatusCode)
	}

	// Metrics show route counters and the inventory gauges.
	res, _ = http.Get(e.base + "/metrics")
	metrics, _ := io.ReadAll(res.Body)
	res.Body.Close()
	for _, want := range []string{
		`http_requests_total{code="201",method="POST",route="/api/v1/movements"} 2`,
		`inventory_movements_rejected_total{reason="insufficient_stock"} 1`,
		`inventory_movements_total{api="rest",kind="ship"} 1`,
		`inventory_write_auth_failures_total{reason="missing_key"} 1`,
		"inventory_products 1",
		"inventory_units_on_hand 5",
		"inventory_low_stock_products 1",
	} {
		if !strings.Contains(string(metrics), want) {
			t.Errorf("metrics missing %q", want)
		}
	}
}

func TestRESTRateLimitPerKey(t *testing.T) {
	e := start(t, "inv_app_rate", 2)
	for i := range 2 {
		if code, _, _ := e.do(t, "POST", "/api/v1/warehouses", apiKey, map[string]any{"code": "R-" + itoa(i), "name": "r"}); code != 201 {
			t.Fatalf("write %d: %d", i, code)
		}
	}
	code, body, h := e.do(t, "POST", "/api/v1/warehouses", apiKey, map[string]any{"code": "R-9", "name": "r"})
	if code != 429 || errCode(body) != "rate_limited" || h.Get("Retry-After") == "" {
		t.Fatalf("3rd write: %d %v %v", code, body, h)
	}
	// Reads are open and not limited.
	if code, _, _ := e.do(t, "GET", "/api/v1/warehouses", "", nil); code != 200 {
		t.Fatalf("read: %d", code)
	}
	// gRPC writes share the per-key bucket.
	_, err := e.rpc.CreateWarehouse(withKey(context.Background()), &pb.CreateWarehouseRequest{Code: "R-10", Name: "r"})
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("grpc after limit: %v", err)
	}
}

func TestGRPCOnSamePort(t *testing.T) {
	e := start(t, "inv_app_grpc", 1000)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// Health and reflection.
	hc, err := healthpb.NewHealthClient(e.conn).Check(ctx, &healthpb.HealthCheckRequest{Service: pb.InventoryService_ServiceDesc.ServiceName})
	if err != nil || hc.Status != healthpb.HealthCheckResponse_SERVING {
		t.Fatalf("health: %v %v", hc, err)
	}
	rs, err := reflectionpb.NewServerReflectionClient(e.conn).ServerReflectionInfo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_ = rs.Send(&reflectionpb.ServerReflectionRequest{MessageRequest: &reflectionpb.ServerReflectionRequest_ListServices{ListServices: "*"}})
	rr, err := rs.Recv()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, s := range rr.GetListServicesResponse().GetService() {
		names = append(names, s.GetName())
	}
	if !strings.Contains(strings.Join(names, ","), "inventory.v1.InventoryService") || !strings.Contains(strings.Join(names, ","), "grpc.health.v1.Health") {
		t.Fatalf("reflection services: %v", names)
	}
	_ = rs.CloseSend()

	// Writes need a key; reads do not.
	req := &pb.CreateProductRequest{Sku: "g-1", Name: "gRPC gadget", Price: &pb.Money{AmountMinor: 4200, Currency: "USD"}, LowStockThreshold: 3}
	if _, err := e.rpc.CreateProduct(ctx, req); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("no key: %v", err)
	}
	bad := metadata.AppendToOutgoingContext(ctx, "x-api-key", "not-a-valid-key-123")
	if _, err := e.rpc.CreateProduct(bad, req); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("bad key: %v", err)
	}
	cp, err := e.rpc.CreateProduct(metadata.AppendToOutgoingContext(ctx, "x-api-key", apiKey), req)
	if err != nil || cp.Product.Sku != "G-1" || cp.Product.Version != 1 {
		t.Fatalf("create: %v %v", cp, err)
	}
	pid := cp.Product.Id
	if _, err := e.rpc.CreateProduct(withKey(ctx), req); status.Code(err) != codes.AlreadyExists {
		t.Fatalf("duplicate: %v", err)
	}

	// Validation errors carry BadRequest field violations.
	_, err = e.rpc.CreateProduct(withKey(ctx), &pb.CreateProductRequest{Sku: "!", Price: &pb.Money{Currency: "nope"}})
	st := status.Convert(err)
	if st.Code() != codes.InvalidArgument || len(st.Details()) != 1 {
		t.Fatalf("validation: %v", err)
	}
	if br, ok := st.Details()[0].(*errdetails.BadRequest); !ok || len(br.FieldViolations) != 3 {
		t.Fatalf("details: %v", st.Details())
	}

	wh, err := e.rpc.CreateWarehouse(withKey(ctx), &pb.CreateWarehouseRequest{Code: "g-wh", Name: "gRPC warehouse"})
	if err != nil {
		t.Fatal(err)
	}
	wid := wh.Warehouse.Id

	// Open the LowStock stream. The new product (0 <= 3) is either in the snapshot or, when the
	// hub had not processed its INSERT notification yet, arrives as LOW right after SYNCED.
	stream, err := e.rpc.LowStock(ctx, &pb.LowStockRequest{})
	if err != nil {
		t.Fatal(err)
	}
	inSnapshot := false
	for {
		ev, err := stream.Recv()
		if err != nil {
			t.Fatalf("snapshot: %v", err)
		}
		if ev.Type == pb.LowStockResponse_TYPE_SYNCED {
			break
		}
		if ev.Type != pb.LowStockResponse_TYPE_SNAPSHOT {
			t.Fatalf("before SYNCED: %v", ev)
		}
		inSnapshot = inSnapshot || ev.Item.ProductId == pid
	}
	if !inSnapshot {
		if ev, err := stream.Recv(); err != nil || ev.Type != pb.LowStockResponse_TYPE_LOW || ev.Item.ProductId != pid {
			t.Fatalf("low after synced: %v %v", ev, err)
		}
	}

	rm, err := e.rpc.RecordMovement(withKey(ctx), &pb.RecordMovementRequest{ProductId: pid, WarehouseId: wid, Kind: pb.MovementKind_MOVEMENT_KIND_RECEIVE, Quantity: 10, Reference: "PO-9"})
	if err != nil || rm.Level.Quantity != 10 || rm.Movement.Actor != "ci" || rm.Movement.Kind != pb.MovementKind_MOVEMENT_KIND_RECEIVE {
		t.Fatalf("receive: %v %v", rm, err)
	}
	if ev, err := stream.Recv(); err != nil || ev.Type != pb.LowStockResponse_TYPE_RECOVERED || ev.Item.OnHand != 10 {
		t.Fatalf("recovered: %v %v", ev, err)
	}

	// Oversell is FAILED_PRECONDITION with a PreconditionFailure detail.
	_, err = e.rpc.RecordMovement(withKey(ctx), &pb.RecordMovementRequest{ProductId: pid, WarehouseId: wid, Kind: pb.MovementKind_MOVEMENT_KIND_SHIP, Quantity: 11})
	st = status.Convert(err)
	if st.Code() != codes.FailedPrecondition || len(st.Details()) != 1 {
		t.Fatalf("oversell: %v", err)
	}
	if pf, ok := st.Details()[0].(*errdetails.PreconditionFailure); !ok || pf.Violations[0].Type != "INSUFFICIENT_STOCK" {
		t.Fatalf("details: %v", st.Details())
	}
	if _, err := e.rpc.RecordMovement(withKey(ctx), &pb.RecordMovementRequest{ProductId: pid, WarehouseId: wid}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("unspecified kind: %v", err)
	}

	// A REST movement shows up on the gRPC stream: both APIs share the domain and NOTIFY.
	if code, body, _ := e.do(t, "POST", "/api/v1/movements", apiKey, map[string]any{"product_id": pid, "warehouse_id": wid, "kind": "ship", "quantity": 8}); code != 201 {
		t.Fatalf("rest ship: %d %v", code, body)
	}
	if ev, err := stream.Recv(); err != nil || ev.Type != pb.LowStockResponse_TYPE_LOW || ev.Item.OnHand != 2 {
		t.Fatalf("low after REST ship: %v %v", ev, err)
	}

	// Reads.
	gp, err := e.rpc.GetProduct(ctx, &pb.GetProductRequest{Key: &pb.GetProductRequest_Sku{Sku: "g-1"}})
	if err != nil || gp.Product.OnHand != 2 || gp.Product.Price.Currency != "USD" {
		t.Fatalf("get: %v %v", gp, err)
	}
	if _, err := e.rpc.GetProduct(ctx, &pb.GetProductRequest{Key: &pb.GetProductRequest_Id{Id: 424242}}); status.Code(err) != codes.NotFound {
		t.Fatalf("not found: %v", err)
	}
	gs, err := e.rpc.GetStock(ctx, &pb.GetStockRequest{ProductId: pid})
	if err != nil || gs.OnHand != 2 || len(gs.Levels) != 1 || gs.Levels[0].WarehouseCode != "G-WH" {
		t.Fatalf("stock: %v %v", gs, err)
	}
	lm, err := e.rpc.ListMovements(ctx, &pb.ListMovementsRequest{ProductId: pid, Limit: 10})
	if err != nil || len(lm.Movements) != 2 || lm.Movements[0].QuantityDelta != -8 {
		t.Fatalf("movements: %v %v", lm, err)
	}
	lp, err := e.rpc.ListProducts(ctx, &pb.ListProductsRequest{LowStockOnly: true})
	if err != nil || len(lp.Products) != 1 {
		t.Fatalf("list low: %v %v", lp, err)
	}
	ll, err := e.rpc.ListLowStock(ctx, &pb.ListLowStockRequest{})
	if err != nil || len(ll.Items) != 1 {
		t.Fatalf("list low stock: %v %v", ll, err)
	}
	lw, err := e.rpc.ListWarehouses(ctx, &pb.ListWarehousesRequest{})
	if err != nil || len(lw.Warehouses) != 1 {
		t.Fatalf("warehouses: %v %v", lw, err)
	}

	// Optimistic concurrency.
	name := "Renamed over gRPC"
	up, err := e.rpc.UpdateProduct(withKey(ctx), &pb.UpdateProductRequest{Id: pid, Version: 1, Name: &name})
	if err != nil || up.Product.Version != 2 {
		t.Fatalf("update: %v %v", up, err)
	}
	if _, err := e.rpc.UpdateProduct(withKey(ctx), &pb.UpdateProductRequest{Id: pid, Version: 1, Name: &name}); status.Code(err) != codes.Aborted {
		t.Fatalf("stale update: %v", err)
	}
	if _, err := e.rpc.DeleteProduct(withKey(ctx), &pb.DeleteProductRequest{Id: pid, Version: 2}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("delete with stock: %v", err)
	}

	// Metrics count gRPC calls by method and code.
	res, _ := http.Get(e.base + "/metrics")
	m, _ := io.ReadAll(res.Body)
	res.Body.Close()
	for _, want := range []string{
		`grpc_server_handled_total{grpc_code="OK",grpc_method="/inventory.v1.InventoryService/RecordMovement"} 1`,
		`grpc_server_handled_total{grpc_code="FailedPrecondition",grpc_method="/inventory.v1.InventoryService/RecordMovement"} 1`,
		`grpc_server_handled_total{grpc_code="Unauthenticated",grpc_method="/inventory.v1.InventoryService/CreateProduct"} 2`,
		`inventory_movements_total{api="grpc",kind="receive"} 1`,
		`inventory_movements_total{api="rest",kind="ship"} 1`,
		"inventory_low_stock_subscribers 1",
	} {
		if !strings.Contains(string(m), want) {
			t.Errorf("metrics missing %q", want)
		}
	}
}

// TestShutdownEndsStreams checks that Shutdown ends an open LowStock stream with UNAVAILABLE and
// returns promptly instead of waiting for the stream.
func TestShutdownEndsStreams(t *testing.T) {
	e := start(t, "inv_app_shutdown", 1000)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	stream, err := e.rpc.LowStock(ctx, &pb.LowStockRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if ev, err := stream.Recv(); err != nil || ev.Type != pb.LowStockResponse_TYPE_SYNCED {
		t.Fatalf("synced: %v %v", ev, err)
	}
	began := time.Now()
	sctx, c := context.WithTimeout(context.Background(), 10*time.Second)
	defer c()
	if err := e.app.Shutdown(sctx); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	if d := time.Since(began); d > 3*time.Second {
		t.Fatalf("shutdown took %v", d)
	}
	_, err = stream.Recv()
	if status.Code(err) != codes.Unavailable && !errors.Is(err, io.EOF) {
		t.Fatalf("stream after shutdown: %v", err)
	}
}
