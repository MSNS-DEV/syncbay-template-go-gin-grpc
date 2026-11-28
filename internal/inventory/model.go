package inventory

import (
	"encoding/base64"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Product is a sellable item. Price is in the currency's minor units.
type Product struct {
	ID                int64     `json:"id"`
	SKU               string    `json:"sku"`
	Name              string    `json:"name"`
	Description       string    `json:"description"`
	PriceMinor        int64     `json:"price_minor"`
	Currency          string    `json:"currency"`
	LowStockThreshold int32     `json:"low_stock_threshold"`
	OnHand            int64     `json:"on_hand"`
	Version           int32     `json:"version"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

// IsLow reports whether the product is at or below its (positive) low-stock threshold.
func (p Product) IsLow() bool { return IsLow(p.OnHand, p.LowStockThreshold) }

// IsLow is the single low-stock rule: a threshold of 0 disables the alert.
func IsLow(onHand int64, threshold int32) bool {
	return threshold > 0 && onHand <= int64(threshold)
}

// Warehouse is a stock location.
type Warehouse struct {
	ID        int64     `json:"id"`
	Code      string    `json:"code"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
}

// StockLevel is the quantity of one product in one warehouse.
type StockLevel struct {
	ProductID     int64     `json:"product_id"`
	WarehouseID   int64     `json:"warehouse_id"`
	WarehouseCode string    `json:"warehouse_code"`
	WarehouseName string    `json:"warehouse_name"`
	Quantity      int32     `json:"quantity"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// Movement is one applied stock change.
type Movement struct {
	ID            int64        `json:"id"`
	ProductID     int64        `json:"product_id"`
	WarehouseID   int64        `json:"warehouse_id"`
	Kind          MovementKind `json:"kind"`
	QuantityDelta int32        `json:"quantity_delta"`
	QuantityAfter int32        `json:"quantity_after"`
	Reference     string       `json:"reference"`
	Note          string       `json:"note"`
	Actor         string       `json:"actor"`
	CreatedAt     time.Time    `json:"created_at"`
}

// LowStockItem is a product at or below its threshold.
type LowStockItem struct {
	ProductID int64  `json:"product_id"`
	SKU       string `json:"sku"`
	Name      string `json:"name"`
	OnHand    int64  `json:"on_hand"`
	Threshold int32  `json:"threshold"`
}

const (
	maxNameLen        = 120
	maxDescriptionLen = 2000
	maxThreshold      = 1_000_000
	// MaxMovementQuantity bounds a single movement.
	MaxMovementQuantity = 1_000_000
	maxReferenceLen     = 64
	maxNoteLen          = 500
)

var (
	skuPattern           = regexp.MustCompile(`^[A-Z0-9][A-Z0-9._-]{1,63}$`)
	warehouseCodePattern = regexp.MustCompile(`^[A-Z0-9][A-Z0-9-]{1,31}$`)
)

// ProductInput is a create request.
type ProductInput struct {
	SKU               string
	Name              string
	Description       string
	PriceMinor        int64
	Currency          string
	LowStockThreshold int32
}

// Normalize trims and upper-cases fields and validates the result.
func (in ProductInput) Normalize() (ProductInput, error) {
	var c collector
	in.SKU = strings.ToUpper(strings.TrimSpace(in.SKU))
	if !skuPattern.MatchString(in.SKU) {
		c.add("sku", "must be 2-64 characters: letters, digits, '.', '_' or '-', starting with a letter or digit")
	}
	in.Name = checkName(&c, "name", in.Name)
	in.Description = checkDescription(&c, in.Description)
	checkPrice(&c, in.PriceMinor)
	cur, ok := NormalizeCurrency(in.Currency)
	if !ok {
		c.add("currency", "must be a supported ISO 4217 code such as USD, EUR or JPY")
	}
	in.Currency = cur
	checkThreshold(&c, in.LowStockThreshold)
	return in, c.err()
}

// ProductPatch is a partial update; nil fields are left unchanged.
type ProductPatch struct {
	Version           int32
	Name              *string
	Description       *string
	PriceMinor        *int64
	Currency          *string
	LowStockThreshold *int32
}

// Normalize validates the set fields. Price and currency must be changed together.
func (p ProductPatch) Normalize() (ProductPatch, error) {
	var c collector
	if p.Version < 1 {
		c.add("version", "is required (the version you read)")
	}
	if p.Name != nil {
		n := checkName(&c, "name", *p.Name)
		p.Name = &n
	}
	if p.Description != nil {
		d := checkDescription(&c, *p.Description)
		p.Description = &d
	}
	if (p.PriceMinor == nil) != (p.Currency == nil) {
		c.add("price", "price_minor and currency must be given together")
	}
	if p.PriceMinor != nil {
		checkPrice(&c, *p.PriceMinor)
	}
	if p.Currency != nil {
		cur, ok := NormalizeCurrency(*p.Currency)
		if !ok {
			c.add("currency", "must be a supported ISO 4217 code such as USD, EUR or JPY")
		}
		p.Currency = &cur
	}
	if p.LowStockThreshold != nil {
		checkThreshold(&c, *p.LowStockThreshold)
	}
	if p.Name == nil && p.Description == nil && p.PriceMinor == nil && p.LowStockThreshold == nil && len(c.fields) == 0 {
		c.add("body", "nothing to update")
	}
	return p, c.err()
}

// WarehouseInput is a create request.
type WarehouseInput struct {
	Code string
	Name string
}

// Normalize trims, upper-cases the code and validates.
func (in WarehouseInput) Normalize() (WarehouseInput, error) {
	var c collector
	in.Code = strings.ToUpper(strings.TrimSpace(in.Code))
	if !warehouseCodePattern.MatchString(in.Code) {
		c.add("code", "must be 2-32 characters: letters, digits or '-', starting with a letter or digit")
	}
	in.Name = checkName(&c, "name", in.Name)
	return in, c.err()
}

func checkName(c *collector, field, v string) string {
	v = strings.TrimSpace(v)
	switch {
	case v == "":
		c.add(field, "is required")
	case !utf8.ValidString(v) || utf8.RuneCountInString(v) > maxNameLen:
		c.add(field, "must be at most "+strconv.Itoa(maxNameLen)+" characters")
	case hasControl(v):
		c.add(field, "must not contain control characters")
	}
	return v
}

func checkDescription(c *collector, v string) string {
	v = strings.TrimSpace(v)
	if !utf8.ValidString(v) || utf8.RuneCountInString(v) > maxDescriptionLen {
		c.add("description", "must be at most "+strconv.Itoa(maxDescriptionLen)+" characters")
	}
	return v
}

func checkPrice(c *collector, v int64) {
	if v < 0 || v > MaxPriceMinor {
		c.add("price_minor", "must be between 0 and "+strconv.FormatInt(MaxPriceMinor, 10)+" minor units")
	}
}

func checkThreshold(c *collector, v int32) {
	if v < 0 || v > maxThreshold {
		c.add("low_stock_threshold", "must be between 0 and "+strconv.Itoa(maxThreshold))
	}
}

func hasControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// Page limits.
const (
	DefaultPageSize = 20
	MaxPageSize     = 100
)

// PageSize clamps a requested limit (0 = default).
func PageSize(limit int) (int, error) {
	if limit == 0 {
		return DefaultPageSize, nil
	}
	if limit < 1 || limit > MaxPageSize {
		return 0, Invalid("limit", "must be between 1 and "+strconv.Itoa(MaxPageSize))
	}
	return limit, nil
}

// EncodeCursor turns the last id of a page into an opaque cursor.
func EncodeCursor(id int64) string {
	if id <= 0 {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString([]byte("id:" + strconv.FormatInt(id, 10)))
}

// DecodeCursor reverses EncodeCursor; an empty cursor is the first page (0).
func DecodeCursor(cur string) (int64, error) {
	if cur == "" {
		return 0, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(cur)
	if err == nil {
		if rest, ok := strings.CutPrefix(string(raw), "id:"); ok {
			if id, err := strconv.ParseInt(rest, 10, 64); err == nil && id > 0 {
				return id, nil
			}
		}
	}
	return 0, Invalid("cursor", "is not a cursor returned by this API")
}
