// Package web serves the server-rendered UI (html/template + embedded assets) and the security
// headers middleware. The UI reads through the service layer and writes through the REST API
// (with an API key the user types), so it never holds a write credential itself.
package web

import (
	"bytes"
	"crypto/rand"
	"embed"
	"encoding/base64"
	"errors"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/config"
	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/inventory"
	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/service"
	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/store"
)

//go:embed templates/*.html
var templateFiles embed.FS

//go:embed static
var staticFiles embed.FS

// AssetVersion is appended to static asset URLs so browsers fetch new files after an upgrade.
const AssetVersion = "1.0.0"

const nonceKey = "csp_nonce"

// Brand is the branding slot.
type Brand struct {
	Name    string
	LogoURL string
	Primary string
	OnBrand string
}

// UI renders pages.
type UI struct {
	svc        *service.Service
	log        *slog.Logger
	brand      Brand
	logoOrigin string
	pages      map[string]*template.Template
}

// New parses the templates.
func New(cfg config.Config, svc *service.Service, log *slog.Logger) (*UI, error) {
	u := &UI{svc: svc, log: log, brand: Brand{Name: cfg.BrandName, LogoURL: cfg.BrandLogoURL, Primary: cfg.BrandPrimary,
		OnBrand: readableOn(cfg.BrandPrimary)}, pages: map[string]*template.Template{}}
	if cfg.BrandLogoURL != "" {
		if lu, err := url.Parse(cfg.BrandLogoURL); err == nil {
			u.logoOrigin = lu.Scheme + "://" + lu.Host
		}
	}
	for _, page := range []string{"home", "product", "message"} {
		t, err := template.New("").Funcs(templateFuncs).ParseFS(templateFiles, "templates/layout.html", "templates/partials.html", "templates/"+page+".html")
		if err != nil {
			return nil, err
		}
		u.pages[page] = t
	}
	return u, nil
}

// Register mounts the UI routes and static assets.
func (u *UI) Register(r gin.IRouter) {
	sub, _ := fs.Sub(staticFiles, "static")
	static := http.StripPrefix("/static/", http.FileServer(http.FS(sub)))
	r.GET("/static/*file", func(c *gin.Context) {
		c.Header("Cache-Control", "public, max-age=86400")
		static.ServeHTTP(c.Writer, c.Request)
	})
	r.GET("/", u.home)
	r.GET("/products/:id", u.product)
}

// SecurityHeaders sets a CSP with a per-request style nonce (for the brand variables) and the usual
// hardening headers on every HTTP response.
func (u *UI) SecurityHeaders() gin.HandlerFunc {
	return func(c *gin.Context) {
		b := make([]byte, 16)
		_, _ = rand.Read(b)
		nonce := base64.StdEncoding.EncodeToString(b)
		c.Set(nonceKey, nonce)
		img := "'self' data:"
		if u.logoOrigin != "" {
			img += " " + u.logoOrigin
		}
		h := c.Writer.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'nonce-"+nonce+"'; img-src "+img+
			"; connect-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		c.Next()
	}
}

type pageData struct {
	Title   string
	Brand   Brand
	Nonce   string
	Version string
	Page    any
}

func (u *UI) render(c *gin.Context, status int, page, title string, data any) {
	var buf bytes.Buffer
	if err := u.pages[page].ExecuteTemplate(&buf, "layout", pageData{Title: title, Brand: u.brand, Nonce: c.GetString(nonceKey),
		Version: AssetVersion, Page: data}); err != nil {
		u.log.Error("render", "page", page, "error", err.Error())
		c.String(http.StatusInternalServerError, "internal error")
		return
	}
	c.Header("Cache-Control", "no-store")
	c.Data(status, "text/html; charset=utf-8", buf.Bytes())
}

func (u *UI) message(c *gin.Context, status int, title, text string) {
	u.render(c, status, "message", title, map[string]any{"Heading": title, "Text": text})
}

type homeData struct {
	Products   []inventory.Product
	Warehouses []inventory.Warehouse
	Low        []inventory.LowStockItem
	Stats      store.Stats
	Query      string
	LowOnly    bool
	NextURL    string
	FirstURL   string
	Paged      bool
	Error      string
	Host       string
	Selected   int64
}

func (u *UI) home(c *gin.Context) {
	ctx := c.Request.Context()
	d := homeData{Query: c.Query("q"), LowOnly: c.Query("low") == "1", Paged: c.Query("cursor") != "", Host: c.Request.Host}
	items, next, err := u.svc.ListProducts(ctx, service.ListProductsParams{Limit: 10, Cursor: c.Query("cursor"), Query: d.Query, LowOnly: d.LowOnly})
	var ve *inventory.ValidationError
	if errors.As(err, &ve) {
		d.Error = ve.Error()
		items, next, err = u.svc.ListProducts(ctx, service.ListProductsParams{Limit: 10})
	}
	if err != nil {
		u.fail(c, err)
		return
	}
	d.Products = items
	q := url.Values{}
	if d.Query != "" {
		q.Set("q", d.Query)
	}
	if d.LowOnly {
		q.Set("low", "1")
	}
	d.FirstURL = "/?" + q.Encode()
	if next != "" {
		q.Set("cursor", next)
		d.NextURL = "/?" + q.Encode()
	}
	if d.Warehouses, err = u.svc.ListWarehouses(ctx); err != nil {
		u.fail(c, err)
		return
	}
	if d.Low, err = u.svc.LowStock(ctx); err != nil {
		u.fail(c, err)
		return
	}
	if d.Stats, err = u.svc.Store.Stats(ctx); err != nil {
		u.fail(c, err)
		return
	}
	u.render(c, http.StatusOK, "home", "Inventory", d)
}

type productData struct {
	Product    inventory.Product
	Levels     []inventory.StockLevel
	Movements  []inventory.Movement
	Warehouses []inventory.Warehouse
	Products   []inventory.Product
	Selected   int64
	WHCode     map[int64]string
}

func (u *UI) product(c *gin.Context) {
	ctx := c.Request.Context()
	p, err := u.svc.GetProduct(ctx, c.Param("id"))
	if errors.Is(err, inventory.ErrNotFound) {
		u.message(c, http.StatusNotFound, "Product not found", "No product has the id or SKU "+strconv.Quote(c.Param("id"))+".")
		return
	}
	if err != nil {
		u.fail(c, err)
		return
	}
	d := productData{Product: p, Products: []inventory.Product{p}, Selected: p.ID, WHCode: map[int64]string{}}
	if d.Levels, _, err = u.svc.GetStock(ctx, p.ID); err != nil {
		u.fail(c, err)
		return
	}
	if d.Movements, _, err = u.svc.ListMovements(ctx, service.ListMovementsParams{ProductID: p.ID, Limit: 20}); err != nil {
		u.fail(c, err)
		return
	}
	if d.Warehouses, err = u.svc.ListWarehouses(ctx); err != nil {
		u.fail(c, err)
		return
	}
	for _, w := range d.Warehouses {
		d.WHCode[w.ID] = w.Code
	}
	u.render(c, http.StatusOK, "product", p.Name, d)
}

func (u *UI) fail(c *gin.Context, err error) {
	if c.Request.Context().Err() != nil {
		c.Abort()
		return
	}
	u.log.Error("page error", "path", c.FullPath(), "error", err.Error())
	u.message(c, http.StatusInternalServerError, "Something went wrong", "The inventory could not be loaded. Check the server logs and try again.")
}

// NotFound renders the 404 page for unknown non-API routes.
func (u *UI) NotFound(c *gin.Context) {
	u.message(c, http.StatusNotFound, "Page not found", "There is nothing at this address.")
}
