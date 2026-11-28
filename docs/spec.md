# Go Gin + gRPC Inventory — architect spec

## Purpose

A production-shaped inventory microservice that shows how to serve a JSON REST API (Gin) and a
gRPC API (google.golang.org/grpc) **on one port**, backed by PostgreSQL, with Prometheus metrics.
It is a starting point for teams that need a typed internal API (gRPC) and a browser/JSON API for
the same domain without running two servers.

## Features

- Products (unique SKU, name, description, price in minor units + ISO 4217 currency, low-stock
  threshold) with optimistic concurrency (`version`).
- Warehouses (unique code, name).
- Stock levels per product × warehouse, never negative (DB `CHECK` + domain rule).
- Stock movements `receive` / `ship` / `adjust`, applied in one transaction with a row lock
  (`SELECT … FOR UPDATE`) on the stock level. A movement that would make stock negative is refused:
  REST `409 insufficient_stock`, gRPC `FAILED_PRECONDITION`.
- Cursor pagination (opaque cursor, `limit` 1–100) with filters on product and movement lists.
- Low-stock list (total on hand across warehouses ≤ threshold, threshold > 0) and a live stream:
  gRPC server-streaming `LowStock` (snapshot, `SYNCED` marker, then updates) and the same events
  over Server-Sent Events for the browser. Updates come from PostgreSQL `LISTEN/NOTIFY`
  (`pg_notify` inside the movement / product-update transaction, so only committed changes notify).
- API keys (`API_KEYS`, comma list) required for every write on REST (`Authorization: Bearer`) and
  gRPC (metadata `authorization: Bearer …` or `x-api-key`). Reads are open. Writes are rate
  limited per key (token bucket, `WRITE_RATE_LIMIT_PER_MINUTE`).
- gRPC health service (`grpc.health.v1`) and server reflection.
- Prometheus `/metrics`: HTTP requests/latency per route, gRPC requests/latency per method and
  code, movement counters, rejected movements, live stream subscribers, inventory gauges
  (products, warehouses, units on hand, low-stock products) read at scrape time.
- Web UI (html/template + embedded assets): product list with search and pagination, product
  detail with stock per warehouse and recent movements, movement form that calls the REST API with
  an API key typed by the user (kept in `sessionStorage` only), live low-stock panel, dark mode
  (system + toggle), branding variables.
- `/health` (one `SELECT 1`), JSON logs (one line per HTTP request and per gRPC call), graceful
  shutdown.

## Single-port design

`http.Server` with `Protocols` = HTTP/1.1 + HTTP/2 + unencrypted HTTP/2 (h2c, prior knowledge).
The root handler sends requests with `ProtoMajor == 2` and `Content-Type: application/grpc*` to
`grpc.Server.ServeHTTP`; everything else goes to Gin. gRPC needs HTTP/2 end to end: clients use
plain-text h2c to the port, or TLS at an HTTP/2-capable edge (Cloudflare with gRPC enabled) that
forwards h2c to the origin. Proxies that downgrade to HTTP/1.1 break gRPC but not REST.

## Data model (PostgreSQL)

| Table | Columns |
| --- | --- |
| `products` | `id bigserial PK`, `sku text UNIQUE`, `name text`, `description text`, `price_minor bigint ≥ 0`, `currency char(3)`, `low_stock_threshold int ≥ 0`, `version int`, `created_at`, `updated_at` |
| `warehouses` | `id bigserial PK`, `code text UNIQUE`, `name text`, `created_at` |
| `stock_levels` | `product_id FK`, `warehouse_id FK`, `quantity int CHECK ≥ 0`, `updated_at`, PK(product, warehouse) |
| `stock_movements` | `id bigserial PK`, `product_id FK`, `warehouse_id FK`, `kind text CHECK (receive/ship/adjust)`, `quantity_delta int ≠ 0`, `quantity_after int ≥ 0`, `reference text`, `note text`, `actor text` (API key label, never the key), `created_at` |

Migrations are embedded SQL files, applied at start under an advisory lock.

## Validation rules

- SKU: 2–64 chars `A-Z 0-9 . _ -`, starts with a letter or digit, normalised to upper case.
- Name 1–120 chars, description ≤ 2000, warehouse code 2–32 (`A-Z 0-9 -`), warehouse name 1–120.
- Price: integer minor units 0 … 10^12; currency one of a fixed ISO 4217 list (with exponent for
  display). REST also accepts nothing but integers for money (no floats).
- Movement quantity: receive/ship 1 … 1,000,000; adjust signed, non-zero, |q| ≤ 1,000,000.
  Reference ≤ 64, note ≤ 500 chars.
- Request bodies ≤ 64 KiB, unknown JSON fields rejected.

## Endpoints

REST (JSON, errors `{"error":{"code","message","details"?}}`):

| Method | Path | Auth |
| --- | --- | --- |
| GET | `/health` | – |
| GET | `/metrics` | – |
| GET | `/api/v1/products?limit&cursor&q&currency&low_stock` | – |
| POST | `/api/v1/products` | key |
| GET | `/api/v1/products/:id` (numeric id or SKU) | – |
| PATCH | `/api/v1/products/:id` (body includes `version`) | key |
| DELETE | `/api/v1/products/:id?version=` (only with zero stock) | key |
| GET | `/api/v1/products/:id/stock` | – |
| GET / POST | `/api/v1/warehouses` | – / key |
| GET | `/api/v1/movements?limit&cursor&product_id&warehouse_id&kind` | – |
| POST | `/api/v1/movements` | key |
| GET | `/api/v1/low-stock` | – |
| GET | `/api/v1/low-stock/stream` (SSE) | – |

gRPC `inventory.v1.InventoryService`: `CreateProduct`, `GetProduct`, `ListProducts`,
`UpdateProduct`, `DeleteProduct`, `CreateWarehouse`, `ListWarehouses`, `GetStock`,
`RecordMovement`, `ListMovements`, `ListLowStock`, `LowStock` (server stream). Plus
`grpc.health.v1.Health` and `grpc.reflection.v1(alpha)`.

Status mapping: validation → 400 / `INVALID_ARGUMENT`; not found → 404 / `NOT_FOUND`; duplicate
SKU/code → 409 / `ALREADY_EXISTS`; version mismatch → 409 / `ABORTED`; insufficient stock or
delete with stock → 409 / `FAILED_PRECONDITION`; missing/invalid key → 401 / `UNAUTHENTICATED`;
rate limited → 429 / `RESOURCE_EXHAUSTED`.

UI: `/` (dashboard), `/products/:id`, `/static/*`.

## Env vars

`DATABASE_URL` (required), `PORT` (8080), `API_KEYS` (required, comma list, each ≥ 16 chars),
`WRITE_RATE_LIMIT_PER_MINUTE` (120), `SEED_DEMO_DATA` (false; true in `.env.example`),
`GRPC_REFLECTION` (true), `DB_MAX_CONNS` (5), `LOG_LEVEL` (info), `BRAND_NAME` (Syncbay),
`BRAND_LOGO_URL`, `BRAND_PRIMARY` (#06b6d4).

## Services

PostgreSQL 16 (`DATABASE_URL`). One extra dedicated connection holds `LISTEN`.

## Non-goals

User accounts and per-user permissions (API keys only), multi-currency conversion, reservations /
orders, gRPC-Web, TLS termination in the app, horizontal fan-out beyond what NOTIFY gives.
