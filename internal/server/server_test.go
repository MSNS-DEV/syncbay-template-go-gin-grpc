package server

import (
	"net/http"
	"testing"
)

func TestIsGRPC(t *testing.T) {
	mk := func(major int, ct string) *http.Request {
		r := &http.Request{ProtoMajor: major, Header: http.Header{}}
		r.Header.Set("Content-Type", ct)
		return r
	}
	if !IsGRPC(mk(2, "application/grpc")) || !IsGRPC(mk(2, "application/grpc+proto")) {
		t.Error("gRPC over HTTP/2 not detected")
	}
	if IsGRPC(mk(1, "application/grpc")) {
		t.Error("HTTP/1.1 must go to Gin (gRPC needs HTTP/2)")
	}
	if IsGRPC(mk(2, "application/json")) {
		t.Error("JSON over HTTP/2 must go to Gin")
	}
}
