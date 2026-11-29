# Contributing to Go Gin + gRPC Inventory

Thanks for helping improve `syncbay-template-go-gin-grpc`. This guide covers the local setup, the test
suites, the commit style and what a pull request needs.

- **Questions:** ask in [Discussions Q&A](https://github.com/MSNS-DEV/syncbay-template-go-gin-grpc/discussions/categories/q-a).
- **Bugs and ideas:** [open an issue](https://github.com/MSNS-DEV/syncbay-template-go-gin-grpc/issues/new/choose). Issues labelled
  [good first issue](https://github.com/MSNS-DEV/syncbay-template-go-gin-grpc/labels/good%20first%20issue) are small and well described.
- **Security problems:** never in public. See [SECURITY.md](SECURITY.md).
- Everyone taking part follows the [Code of Conduct](CODE_OF_CONDUCT.md).

Before you start on a larger change, open an issue or a discussion first, so that we can agree on the
approach. Templates stay small on purpose.

## Development setup

### With Docker

```bash
docker compose up
```

Open <http://localhost:8080>. Migrations run when the app starts. The README's
[Quick start](README.md#quick-start) lists the demo data, logins and host ports.

### Without Docker

Requires Go 1.27 and PostgreSQL 14+.

```bash
export DATABASE_URL=postgres://user:pass@localhost:5432/inventory?sslmode=disable
export API_KEYS=$(openssl rand -hex 32) SEED_DEMO_DATA=true
go run ./cmd/server
```

Change the API in `proto/inventory/v1/inventory.proto`, then run `make proto`. It installs `protoc-gen-go` and `protoc-gen-go-grpc` at pinned versions and runs `buf` from npm. Commit the regenerated `gen/`; CI fails when `gen/` is stale.

## Running the tests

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

CI (`.github/workflows/ci.yml`, job `ci`) runs these suites on every push and pull request, and `main`
only accepts changes that pass it.

## Conventions

- **Configuration comes only from environment variables.** Add every new variable to `.env.example`
  (with a comment), to the README's variable table and, if people set it when deploying, to
  `syncbay.json`. A missing required variable must stop the app at start-up with a clear message.
- **Migrations** run at start-up and must be idempotent.
- **Security:** validate every input, use parameterised queries, never log secrets, tokens or
  personal data, and keep the container non-root.
- **Footprint:** keep dependencies few, pinned to exact versions, with the lockfile committed. If you
  change the `Dockerfile` or dependencies, measure again as described in the README's "Measured
  footprint" section and update `docs/metrics.json`.
- **UI:** semantic HTML with labels and visible focus, AA contrast, usable from 360 px wide, and dark
  mode. The end-to-end suite refreshes `docs/screenshots/`; commit them when the UI changes.
- **Docs:** `docs/spec.md` describes the behaviour; update it together with the code. Add user-visible
  changes to `CHANGELOG.md` under `## [Unreleased]`.

## Commit style

Commits follow [Conventional Commits](https://www.conventionalcommits.org/en/v1.0.0/):
`type(optional scope): summary`, in the imperative mood and at most 72 characters, for example

```text
fix(security): cap concurrent low-stock streams at 1000
```

Types used in this repository: `feat`, `fix`, `docs`, `test`, `build`, `ci`, `chore`, `refactor` and
`perf`. Security fixes use `fix(security):`. Explain the reason for the change in the body. Mark a
breaking change with `!` after the type and a `BREAKING CHANGE:` footer.

## Pull request checklist

- [ ] `make lint` and `make test` pass (`make test-integration` with `TEST_DATABASE_URL` for store, hub or API changes).
- [ ] Proto changes: `make proto` ran and the regenerated `gen/` is committed.
- [ ] New or changed env vars are in `.env.example`, the README table and `syncbay.json` (if people set them).
- [ ] `docs/spec.md`, the README and `CHANGELOG.md` (`## [Unreleased]`) are up to date.
- [ ] No secrets, tokens or personal data in code, logs, fixtures or screenshots.
- [ ] One topic per pull request, with commits in the style above.

Draft pull requests are welcome if you want early feedback.

## Licence

By contributing, you agree that your contributions are licensed under the [MIT licence](LICENSE)
of this repository.
