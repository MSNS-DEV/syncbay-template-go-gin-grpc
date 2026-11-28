package web

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/config"
)

func TestReadableOn(t *testing.T) {
	cases := map[string]string{"#06b6d4": "#0b1220", "#000000": "#ffffff", "#fff": "#0b1220", "#1e3a8a": "#ffffff", "bad": "#0b1220"}
	for in, want := range cases {
		if got := readableOn(in); got != want {
			t.Errorf("readableOn(%s) = %s, want %s", in, got, want)
		}
	}
}

func TestTemplateFuncs(t *testing.T) {
	signed := templateFuncs["signed"].(func(int32) string)
	if signed(5) != "+5" || signed(-1200) != "-1,200" {
		t.Errorf("signed: %s %s", signed(5), signed(-1200))
	}
}

func TestPagesParseAndHeaders(t *testing.T) {
	cfg := config.Config{BrandName: "Acme", BrandPrimary: "#ff0000", BrandLogoURL: "https://cdn.example.com/logo.png"}
	u, err := New(cfg, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(u.SecurityHeaders())
	u.Register(r)
	r.NoRoute(u.NotFound)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/nowhere", nil))
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "Acme") || !strings.Contains(w.Body.String(), "--brand-primary:#ff0000") {
		t.Fatalf("404 page: %d %s", w.Code, w.Body.String())
	}
	csp := w.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "img-src 'self' data: https://cdn.example.com") || !strings.Contains(csp, "'nonce-") {
		t.Fatalf("csp: %s", csp)
	}
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/static/app.js", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Header().Get("Content-Type"), "javascript") {
		t.Fatalf("static: %d %s", w.Code, w.Header().Get("Content-Type"))
	}
}
