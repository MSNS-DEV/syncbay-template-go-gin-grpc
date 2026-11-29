# Changelog

All notable changes to this project are documented in this file.
The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [1.0.0] - 2026-11-28

### Added

- Inventory service with REST (Gin 1.12) and gRPC (grpc-go 1.85, protobuf 1.36) served on one port over
  HTTP/1.1, HTTP/2 and h2c, built with Go 1.27; govulncheck reports no known vulnerabilities.
- Products, warehouses, stock levels and receive/ship/adjust movements, applied atomically with row locks
  so stock never goes negative; optimistic concurrency on products; cursor pagination and filters.
- `LowStock` server-streaming RPC and an SSE stream fed by PostgreSQL LISTEN/NOTIFY.
- API-key auth for writes on both APIs with a per-key rate limit; gRPC health service and reflection.
- Prometheus metrics per HTTP route and gRPC method plus inventory gauges; JSON logs; `/health`.
- Web UI with search, product detail, movement form, live low-stock list, dark mode and branding.
- Scratch image (25 MB unpacked) running as non-root, compose stack, `syncbay.json`, CI workflow,
  unit, integration and Playwright/gRPC end-to-end tests.
- Community health files (contributing guide, Contributor Covenant 2.1, security policy, issue
  forms, pull request template) and a `release-announce` workflow that posts release notes to the
  Announcements discussion category.

### Security

- At most 1000 low-stock streams (SSE and gRPC `LowStock`) are open at once; beyond that REST
  answers `503 too_many_streams` with `Retry-After` and gRPC `RESOURCE_EXHAUSTED`, so
  unauthenticated clients cannot exhaust memory.
