package inventory

import (
	"strconv"
	"strings"
	"unicode/utf8"
)

// MovementKind is receive, ship or adjust.
type MovementKind string

// Movement kinds.
const (
	Receive MovementKind = "receive"
	Ship    MovementKind = "ship"
	Adjust  MovementKind = "adjust"
)

// ParseMovementKind accepts the lower-case kind names.
func ParseMovementKind(s string) (MovementKind, bool) {
	switch k := MovementKind(strings.ToLower(strings.TrimSpace(s))); k {
	case Receive, Ship, Adjust:
		return k, true
	}
	return "", false
}

// MovementInput is a request to change stock.
type MovementInput struct {
	ProductID   int64
	WarehouseID int64
	Kind        MovementKind
	// Quantity is positive for receive/ship and a signed delta for adjust.
	Quantity  int32
	Reference string
	Note      string
}

// Normalize validates the request and returns the signed delta to apply.
func (in MovementInput) Normalize() (MovementInput, int32, error) {
	var c collector
	if in.ProductID <= 0 {
		c.add("product_id", "is required")
	}
	if in.WarehouseID <= 0 {
		c.add("warehouse_id", "is required")
	}
	var delta int32
	switch in.Kind {
	case Receive, Ship:
		if in.Quantity < 1 || in.Quantity > MaxMovementQuantity {
			c.add("quantity", "must be between 1 and "+strconv.Itoa(MaxMovementQuantity))
		} else if in.Kind == Receive {
			delta = in.Quantity
		} else {
			delta = -in.Quantity
		}
	case Adjust:
		if in.Quantity == 0 || in.Quantity < -MaxMovementQuantity || in.Quantity > MaxMovementQuantity {
			c.add("quantity", "must be a non-zero change between -"+strconv.Itoa(MaxMovementQuantity)+" and "+strconv.Itoa(MaxMovementQuantity))
		} else {
			delta = in.Quantity
		}
	default:
		c.add("kind", "must be receive, ship or adjust")
	}
	in.Reference = strings.TrimSpace(in.Reference)
	if utf8.RuneCountInString(in.Reference) > maxReferenceLen || hasControl(in.Reference) {
		c.add("reference", "must be at most "+strconv.Itoa(maxReferenceLen)+" printable characters")
	}
	in.Note = strings.TrimSpace(in.Note)
	if !utf8.ValidString(in.Note) || utf8.RuneCountInString(in.Note) > maxNoteLen {
		c.add("note", "must be at most "+strconv.Itoa(maxNoteLen)+" characters")
	}
	if err := c.err(); err != nil {
		return in, 0, err
	}
	return in, delta, nil
}

// ApplyDelta is the stock rule: the result must stay within 0 … MaxInt32.
func ApplyDelta(current, delta int32) (int32, error) {
	next := int64(current) + int64(delta)
	if next < 0 {
		return current, &InsufficientStockError{Available: current, Requested: -delta}
	}
	if next > 2_147_483_647 {
		return current, Invalid("quantity", "would exceed the maximum stock level")
	}
	return int32(next), nil
}
