# Go Gin + gRPC Inventory

**An inventory microservice that serves a JSON REST API (Gin) and a gRPC API on one port, with stock movements that can never oversell, a live low-stock stream and Prometheus metrics, in a 25 MB scratch image.**

![Inventory dashboard](docs/screenshots/home-light.png)

[![Deploy to Syncbay](https://syncbay.app/button.svg)](https://syncbay.app/new?template=MSNS-DEV/syncbay-template-go-gin-grpc)

## Features

- **REST and gRPC on one port.** One `http.Server` speaks HTTP/1.1, HTTP/2 and plain-text HTTP/2 (h2c). Requests with `Content-Type: application/grpc` over HTTP/2 go to `grpc.Server`, everything else to Gin. Both APIs call the same service layer, so validation, errors and side effects match.
- **Products, warehouses, stock levels.** Unique SKUs, prices as integer minor units with an ISO 4217 currency, per-product low-stock thresholds, optimistic concurrency through a `version` field (`409 version_conflict` / `ABORTED`).
- **Atomic stock movements.** `receive`, `ship` and `adjust` run in one transaction that locks the stock row (`SELECT … FOR UPDATE`). Stock never goes negative: an oversell is `409 insufficient_stock` on REST and `FAILED_PRECONDITION` (with a `PreconditionFailure` detail) on gRPC. A test fires 50 concurrent ships at 30 units and checks that exactly 30 succeed.
- **Live low-stock stream.** Database triggers call `pg_notify` on every committed change, a single `LISTEN` connection feeds an in-memory set, and the server fans it out. You get the `LowStock` server-streaming RPC (snapshot, `SYNCED`, then `LOW` / `RECOVERED`) and the same events over Server-Sent Events for browsers. The listener reconnects and resyncs on its own. At most 1000 streams are open at once (SSE `503 too_many_streams`, gRPC `RESOURCE_EXHAUSTED` beyond that), so unauthenticated clients cannot exhaust memory.
- **API keys for writes.** `API_KEYS` (comma list, optional `label:key`) is required for every write: `Authorization: Bearer` on REST, `authorization` or `x-api-key` metadata on gRPC. Reads are open. Writes are rate limited per key with a token bucket, and REST and gRPC share the bucket.
- **Observability.** `/metrics` exports HTTP requests and latency per route template, gRPC calls per method and code, applied and rejected movements, auth failures, stream subscribers, and inventory gauges read at scrape time. Logs are JSON, one line per request or call. `/health` runs a `SELECT 1`. The gRPC health service and server reflection are built in.
- **Web UI.** Server-rendered (html/template, embedded assets): browse and search products, open stock per warehouse with the movement history, record a movement with an API key, and watch the low-stock list update live. It has dark mode and a brand colour, name and logo.
- **Production-shaped.** Embedded SQL migrations run under an advisory lock at start. Graceful shutdown sets health to NOT_SERVING, ends the streams, drains HTTP/2 with GOAWAY, then calls gRPC `GracefulStop` and closes the pool. The image is scratch, runs as a non-root user and has a self-probing `HEALTHCHECK`.

## Quick start

```bash
docker compose up
```

Open <http://localhost:8080>. The stack seeds two warehouses and seven products, three of them low on stock. The default write key is `dev-key-change-me-0123456789`; set `API_KEYS` to replace it.

```bash
# REST
curl -s localhost:8080/api/v1/low-stock
curl -s -X POST localhost:8080/api/v1/movements \
  -H 'Authorization: Bearer dev-key-change-me-0123456789' -H 'Content-Type: application/json' \
  -d '{"product_id":4,"warehouse_id":1,"kind":"ship","quantity":99}'      # 409 insufficient_stock

# gRPC on the same port (h2c), with reflection
grpcurl -plaintext localhost:8080 list
grpcurl -plaintext localhost:8080 inventory.v1.InventoryService/LowStock     # keeps streaming
grpcurl -plaintext -H 'authorization: Bearer dev-key-change-me-0123456789' \
  -d '{"product_id":4,"warehouse_id":1,"kind":"MOVEMENT_KIND_RECEIVE","quantity":10}' \
  localhost:8080 inventory.v1.InventoryService/RecordMovement
```

## Local development without Docker

Requires Go 1.27 and PostgreSQL 14+.

```bash
export DATABASE_URL=postgres://user:pass@localhost:5432/inventory?sslmode=disable
export API_KEYS=$(openssl rand -hex 32) SEED_DEMO_DATA=true
go run ./cmd/server
```

Change the API in `proto/inventory/v1/inventory.proto`, then run `make proto`. It installs `protoc-gen-go` and `protoc-gen-go-grpc` at pinned versions and runs `buf` from npm. Commit the regenerated `gen/`; CI fails when `gen/` is stale.

## Environment variables

| Variable | Default | Description |
| --- | --- | --- |
| `DATABASE_URL` | – (required) | PostgreSQL connection string |
| `API_KEYS` | – (required) | Comma-separated write keys, `key` or `label:key`, each ≥ 16 characters. The label (default `key-1`, …) is recorded on movements and in logs; keys never are |
| `PORT` | `8080` | Port for REST, gRPC, UI, `/health` and `/metrics` |
| `WRITE_RATE_LIMIT_PER_MINUTE` | `120` | Writes per API key per minute (burst of the same size) |
| `SEED_DEMO_DATA` | `false` (`true` in compose) | Seed demo warehouses and products into an empty database |
| `GRPC_REFLECTION` | `true` | Register gRPC server reflection |
| `DB_MAX_CONNS` | `5` | Pool size; one connection is held for `LISTEN` |
| `SHUTDOWN_GRACE_SECONDS` | `10` | How long SIGTERM waits for in-flight requests |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error` |
| `BRAND_NAME` | `Syncbay` | Name in the header |
| `BRAND_LOGO_URL` | – | Optional logo URL (http/https) |
| `BRAND_PRIMARY` | `#06b6d4` | Accent colour (hex) |

## Architecture

```mermaid
flowchart LR
  B[Browser] -- HTTP/1.1 or h2 --> S
  C[gRPC client] -- h2c / h2 --> S
  subgraph S[one http.Server on :PORT]
    D{HTTP/2 and<br>application/grpc?}
    D -- no --> G[Gin: REST /api/v1, UI, /health, /metrics]
    D -- yes --> R[grpc.Server: InventoryService, health, reflection]
  end
  G --> SV[service layer + domain rules]
  R --> SV
  SV --> PG[(PostgreSQL)]
  PG -- NOTIFY inventory_changed --> H[low-stock hub: one LISTEN conn]
  H -- SSE --> B
  H -- LowStock stream --> C
```

- `proto/` holds the API contract and `gen/` the committed generated code.
- `internal/inventory` has the pure domain rules (validation, money, movement arithmetic). `internal/service` is the use cases both transports share. `internal/store` is pgx with embedded migrations. `internal/lowstock` is the LISTEN/NOTIFY hub.
- `internal/restapi` (Gin) and `internal/grpcapi` (interceptors for auth, rate limits, logging, metrics and recovery) are the two transports. `internal/server` switches between them, `internal/app` wires everything and owns the shutdown order.

**gRPC behind proxies.** gRPC needs HTTP/2 end to end. Clients connect with plain-text h2c directly to the port (as the tests do), or through an edge that terminates TLS and forwards HTTP/2 to the origin, for example Cloudflare with gRPC enabled and an h2c or `http2Origin` upstream. A proxy that downgrades to HTTP/1.1 keeps REST, the UI and SSE working but breaks gRPC. In that case, expose gRPC through an HTTP/2-capable route.

## Tests

```bash
make lint                     # gofmt, go vet, staticcheck
make vuln                     # govulncheck (0 known vulnerabilities at release)
make test                     # unit tests
TEST_DATABASE_URL=postgres://user:pass@localhost:5432/postgres?sslmode=disable make test-integration
docker compose up -d --wait && (cd e2e && npm ci && npx playwright install chromium && E2E_BASE_URL=http://localhost:8080 npm test)
```

- **Unit tests:** validation, money formatting and parsing, movement rules, cursors, the API-key guard and rate limiter, config, gRPC status mapping, protocol switching, templates and headers.
- **Integration tests** (real PostgreSQL; each package creates its own database):
  - store CRUD, pagination and filters;
  - 50 concurrent ships that never oversell, plus a mixed two-warehouse run;
  - NOTIFY stream events, listener reconnect and resync;
  - REST flow, rate limits and a real gRPC client over h2c on the same port as REST (health, reflection, error details, LowStock fed by a REST movement);
  - shutdown ending open streams.
- **End-to-end tests** against the compose stack:
  - Playwright: health, browse and search, a movement through the UI with an API key, the insufficient-stock error, the live low-stock list, `/metrics`, dark mode;
  - Node gRPC smoke test with `@grpc/grpc-js`: health, auth, oversell, the LowStock stream.

## Measured footprint

Measured on 2026-11-28 with Docker 29 on Linux; the raw numbers are in [`docs/metrics.json`](docs/metrics.json). Your hardware will give different numbers.

| Metric | Value |
| --- | --- |
| Image size (`docker image inspect`) | 34.1 MB |
| Unpacked filesystem | 24.9 MB |
| Compressed layers (push / pull) | 9.2 MB |
| Idle memory, app container | 6.6 MB |
| Cold start until `/health` answers 200 | 942 ms (0.9 s) |
| Base images | `golang:1.27-alpine`, `scratch`, `postgres:16-alpine` |

Image size is `docker image inspect --format '{{.Size}}'` divided by 10⁶. Idle memory is `docker stats --no-stream` for the app container after the stack is healthy, five requests and 60 s of idle time. Cold start is the time from `docker compose up -d app`, with the database services already healthy, until `/health` answers 200. imageSizeMB is `docker image inspect .Size` on Docker 29 with the containerd image store, which counts compressed layers plus the unpacked snapshot; unpackedSizeMB is the filesystem size (static 24.7 MB binary + CA bundle), compressedSizeMB the pushed/pulled layer size. coldStartMs includes migrations and demo seeding on an empty database.

## Deploy on Syncbay

Click **Deploy to Syncbay** above. `syncbay.json` provisions PostgreSQL (`DATABASE_URL`), generates one write key into `API_KEYS`, and routes `/health` as the health check. Find the generated key in the service's variables. To give each client its own key, add more as `label:key` entries.

## Community

- **Questions and ideas:** [Discussions](https://github.com/MSNS-DEV/syncbay-template-go-gin-grpc/discussions). Ask in Q&A, and share what you built in Show and tell.
- **Bugs and feature requests:** [open an issue](https://github.com/MSNS-DEV/syncbay-template-go-gin-grpc/issues/new/choose). New here? Try a [good first issue](https://github.com/MSNS-DEV/syncbay-template-go-gin-grpc/labels/good%20first%20issue).
- **Contributing:** read [CONTRIBUTING.md](CONTRIBUTING.md) and the [Code of Conduct](CODE_OF_CONDUCT.md).
- **Security:** report vulnerabilities privately, as described in [SECURITY.md](SECURITY.md).

## Licence

MIT, see [LICENSE](LICENSE).

---

Built by [MSNS-DEV](https://github.com/MSNS-DEV) · Deploy on [Syncbay](https://syncbay.app)
