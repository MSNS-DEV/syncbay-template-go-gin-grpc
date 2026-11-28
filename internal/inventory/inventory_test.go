package inventory

import (
	"errors"
	"strings"
	"testing"
)

func fieldsOf(t *testing.T, err error) map[string]bool {
	t.Helper()
	var ve *ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("want ValidationError, got %v", err)
	}
	m := map[string]bool{}
	for _, f := range ve.Fields {
		m[f.Field] = true
	}
	return m
}

func TestFormatMoney(t *testing.T) {
	cases := []struct {
		amount int64
		cur    string
		want   string
	}{
		{0, "USD", "0.00 USD"},
		{5, "USD", "0.05 USD"},
		{123456, "EUR", "1,234.56 EUR"},
		{1500, "JPY", "1,500 JPY"},
		{1234, "KWD", "1.234 KWD"},
		{-250, "USD", "-2.50 USD"},
		{100000000000, "GBP", "1,000,000,000.00 GBP"},
	}
	for _, c := range cases {
		if got := FormatMoney(c.amount, c.cur); got != c.want {
			t.Errorf("FormatMoney(%d, %s) = %q, want %q", c.amount, c.cur, got, c.want)
		}
	}
}

func TestParseMoney(t *testing.T) {
	ok := map[string]int64{"12": 1200, "12.5": 1250, "12.05": 1205, "0.99": 99, "0": 0}
	for in, want := range ok {
		got, err := ParseMoney(in, "USD")
		if err != nil || got != want {
			t.Errorf("ParseMoney(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	if got, err := ParseMoney("1500", "JPY"); err != nil || got != 1500 {
		t.Errorf("JPY: %d %v", got, err)
	}
	for _, bad := range []string{"", "-1", "+1", "1.234", "1.", ".5", "1e3", "abc", "10000000000.01", "1,000"} {
		if _, err := ParseMoney(bad, "USD"); err == nil {
			t.Errorf("ParseMoney(%q) accepted", bad)
		}
	}
	if _, err := ParseMoney("1.5", "JPY"); err == nil {
		t.Error("JPY with decimals accepted")
	}
}

func TestNormalizeCurrency(t *testing.T) {
	if c, ok := NormalizeCurrency(" usd "); !ok || c != "USD" {
		t.Errorf("got %q %v", c, ok)
	}
	if _, ok := NormalizeCurrency("XYZ"); ok {
		t.Error("XYZ accepted")
	}
}

func TestProductInputNormalize(t *testing.T) {
	in := ProductInput{SKU: " ab-100.x ", Name: "  Widget ", PriceMinor: 999, Currency: "eur", LowStockThreshold: 5}
	out, err := in.Normalize()
	if err != nil {
		t.Fatal(err)
	}
	if out.SKU != "AB-100.X" || out.Name != "Widget" || out.Currency != "EUR" {
		t.Fatalf("not normalised: %+v", out)
	}

	bad := ProductInput{SKU: "-x", Name: "", Description: strings.Repeat("d", 2001), PriceMinor: -1, Currency: "zzz", LowStockThreshold: -1}
	_, err = bad.Normalize()
	f := fieldsOf(t, err)
	for _, want := range []string{"sku", "name", "description", "price_minor", "currency", "low_stock_threshold"} {
		if !f[want] {
			t.Errorf("missing error for %s (%v)", want, err)
		}
	}
	if _, err := (ProductInput{SKU: "OK1", Name: "a\x00b", Currency: "USD"}).Normalize(); !fieldsOf(t, err)["name"] {
		t.Error("control characters in name accepted")
	}
	if _, err := (ProductInput{SKU: "OK1", Name: "x", Currency: "USD", PriceMinor: MaxPriceMinor + 1}).Normalize(); !fieldsOf(t, err)["price_minor"] {
		t.Error("price over the cap accepted")
	}
}

func TestProductPatchNormalize(t *testing.T) {
	name := "  New "
	p, err := ProductPatch{Version: 1, Name: &name}.Normalize()
	if err != nil || *p.Name != "New" {
		t.Fatalf("%v %v", err, p)
	}
	if _, err := (ProductPatch{Version: 1}).Normalize(); !fieldsOf(t, err)["body"] {
		t.Error("empty patch accepted")
	}
	if _, err := (ProductPatch{Name: &name}).Normalize(); !fieldsOf(t, err)["version"] {
		t.Error("missing version accepted")
	}
	price := int64(100)
	if _, err := (ProductPatch{Version: 2, PriceMinor: &price}).Normalize(); !fieldsOf(t, err)["price"] {
		t.Error("price without currency accepted")
	}
	cur := "jpy"
	p, err = ProductPatch{Version: 2, PriceMinor: &price, Currency: &cur}.Normalize()
	if err != nil || *p.Currency != "JPY" {
		t.Fatalf("%v %v", err, p)
	}
}

func TestWarehouseInput(t *testing.T) {
	w, err := WarehouseInput{Code: " ber-1 ", Name: "Berlin"}.Normalize()
	if err != nil || w.Code != "BER-1" {
		t.Fatalf("%v %v", w, err)
	}
	f := fieldsOf(t, func() error { _, err := (WarehouseInput{Code: "b", Name: " "}).Normalize(); return err }())
	if !f["code"] || !f["name"] {
		t.Errorf("got %v", f)
	}
	if _, err := (WarehouseInput{Code: "A_B", Name: "x"}).Normalize(); err == nil {
		t.Error("underscore in code accepted")
	}
}

func TestMovementNormalize(t *testing.T) {
	cases := []struct {
		kind  MovementKind
		qty   int32
		delta int32
		ok    bool
	}{
		{Receive, 5, 5, true},
		{Ship, 5, -5, true},
		{Adjust, -3, -3, true},
		{Adjust, 7, 7, true},
		{Receive, 0, 0, false},
		{Receive, -1, 0, false},
		{Ship, 0, 0, false},
		{Ship, -2, 0, false},
		{Adjust, 0, 0, false},
		{Receive, MaxMovementQuantity + 1, 0, false},
		{Adjust, -MaxMovementQuantity - 1, 0, false},
		{"teleport", 1, 0, false},
	}
	for _, c := range cases {
		_, d, err := MovementInput{ProductID: 1, WarehouseID: 1, Kind: c.kind, Quantity: c.qty}.Normalize()
		if (err == nil) != c.ok || d != c.delta {
			t.Errorf("%s %d: delta %d err %v", c.kind, c.qty, d, err)
		}
	}
	_, _, err := MovementInput{Kind: Receive, Quantity: 1, Reference: strings.Repeat("r", 65), Note: strings.Repeat("n", 501)}.Normalize()
	f := fieldsOf(t, err)
	for _, want := range []string{"product_id", "warehouse_id", "reference", "note"} {
		if !f[want] {
			t.Errorf("missing %s", want)
		}
	}
}

func TestParseMovementKind(t *testing.T) {
	if k, ok := ParseMovementKind(" SHIP "); !ok || k != Ship {
		t.Errorf("%v %v", k, ok)
	}
	if _, ok := ParseMovementKind("move"); ok {
		t.Error("unknown kind accepted")
	}
}

func TestApplyDelta(t *testing.T) {
	if n, err := ApplyDelta(10, -10); err != nil || n != 0 {
		t.Errorf("ship all: %d %v", n, err)
	}
	if n, err := ApplyDelta(0, 4); err != nil || n != 4 {
		t.Errorf("receive: %d %v", n, err)
	}
	_, err := ApplyDelta(3, -4)
	if !errors.Is(err, ErrInsufficientStock) {
		t.Fatalf("oversell allowed: %v", err)
	}
	var ise *InsufficientStockError
	if !errors.As(err, &ise) || ise.Available != 3 || ise.Requested != 4 {
		t.Errorf("details: %+v", ise)
	}
	if _, err := ApplyDelta(2_147_483_000, 1_000); err == nil {
		t.Error("overflow allowed")
	}
}

func TestIsLow(t *testing.T) {
	if IsLow(0, 0) {
		t.Error("threshold 0 must disable alerts")
	}
	if !IsLow(5, 5) || !IsLow(0, 1) || IsLow(6, 5) {
		t.Error("boundary wrong")
	}
}

func TestCursor(t *testing.T) {
	c := EncodeCursor(42)
	if id, err := DecodeCursor(c); err != nil || id != 42 {
		t.Fatalf("%d %v", id, err)
	}
	if id, err := DecodeCursor(""); err != nil || id != 0 {
		t.Fatalf("empty: %d %v", id, err)
	}
	for _, bad := range []string{"42", "!!", EncodeCursor(0) + "x", "aWQ6LTE"} {
		if _, err := DecodeCursor(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if EncodeCursor(0) != "" {
		t.Error("cursor for 0 must be empty")
	}
}

func TestPageSize(t *testing.T) {
	if n, _ := PageSize(0); n != DefaultPageSize {
		t.Error("default")
	}
	if _, err := PageSize(101); err == nil {
		t.Error("101 accepted")
	}
	if _, err := PageSize(-1); err == nil {
		t.Error("-1 accepted")
	}
}
