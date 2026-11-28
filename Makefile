# Developer shortcuts. CI runs the same commands (see .github/workflows/ci.yml).
PROTOC_GEN_GO_VERSION      := v1.36.12
PROTOC_GEN_GO_GRPC_VERSION := v1.6.2
BUF_VERSION                := 1.75.0
STATICCHECK_VERSION        := v0.8.2
GOVULNCHECK_VERSION        := v1.10.0
GOBIN                      := $(shell go env GOPATH)/bin

.PHONY: proto lint test test-integration vuln

# Regenerate gen/ from proto/ (buf comes from npm, the plugins from the Go module proxy).
proto:
	go install google.golang.org/protobuf/cmd/protoc-gen-go@$(PROTOC_GEN_GO_VERSION)
	go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@$(PROTOC_GEN_GO_GRPC_VERSION)
	npx --yes @bufbuild/buf@$(BUF_VERSION) lint
	PATH="$(GOBIN):$(PATH)" npx --yes @bufbuild/buf@$(BUF_VERSION) generate

lint:
	test -z "$(shell gofmt -l .)"
	go vet ./... && go vet -tags integration ./...
	go run honnef.co/go/tools/cmd/staticcheck@$(STATICCHECK_VERSION) ./...

test:
	go test -race ./...

# Needs TEST_DATABASE_URL (any database on the server; the tests create their own).
test-integration:
	go test -race -count=1 -tags integration ./...

vuln:
	go run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./...
