# syntax=docker/dockerfile:1

# ---- build: static Go binary ----
FROM golang:1.27-alpine AS build
WORKDIR /src
ENV CGO_ENABLED=0 GOFLAGS=-mod=readonly GOTOOLCHAIN=local
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY gen ./gen
COPY internal ./internal
# nomsgpack drops Gin's MessagePack codec (unused here), about 6 MB of binary.
RUN go build -tags nomsgpack -trimpath -ldflags "-s -w" -o /out/server ./cmd/server

# Minimal passwd/group so the runtime user has a name; CA roots for TLS database connections.
RUN mkdir -p /out/etc && \
    echo 'nonroot:x:65532:65532:nonroot:/nonexistent:/sbin/nologin' > /out/etc/passwd && \
    echo 'nonroot:x:65532:' > /out/etc/group

# ---- runtime: scratch, non-root ----
FROM scratch
COPY --from=build /out/etc/passwd /out/etc/group /etc/
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/server /server
ENV PORT=8080
# REST, gRPC (h2c), the web UI, /health and /metrics all share this port.
EXPOSE 8080
USER 65532:65532
# No shell in scratch: the binary probes its own /health.
HEALTHCHECK --interval=10s --timeout=4s --start-period=10s --retries=3 CMD ["/server", "-healthcheck"]
CMD ["/server"]
