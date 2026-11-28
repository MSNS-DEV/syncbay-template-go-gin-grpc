// Package inventory holds the transport-independent domain rules: validation, money and stock
// movement arithmetic. REST and gRPC handlers both call into it, so the two APIs behave the same.
package inventory

import (
	"errors"
	"strings"
)

// Domain errors. Transports map them to HTTP / gRPC status codes.
var (
	ErrNotFound          = errors.New("not found")
	ErrAlreadyExists     = errors.New("already exists")
	ErrVersionConflict   = errors.New("version conflict: the record was changed by someone else, reload and retry")
	ErrInsufficientStock = errors.New("insufficient stock")
	ErrHasStock          = errors.New("product still has stock on hand")
)

// FieldError is one invalid input field.
type FieldError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

// ValidationError collects every invalid field of a request.
type ValidationError struct {
	Fields []FieldError
}

func (e *ValidationError) Error() string {
	parts := make([]string, len(e.Fields))
	for i, f := range e.Fields {
		parts[i] = f.Field + ": " + f.Message
	}
	return "invalid input: " + strings.Join(parts, "; ")
}

type collector struct{ fields []FieldError }

func (c *collector) add(field, msg string) { c.fields = append(c.fields, FieldError{field, msg}) }

func (c *collector) err() error {
	if len(c.fields) == 0 {
		return nil
	}
	return &ValidationError{Fields: c.fields}
}

// Invalid builds a ValidationError for a single field.
func Invalid(field, msg string) error {
	return &ValidationError{Fields: []FieldError{{field, msg}}}
}

// InsufficientStockError carries the numbers behind ErrInsufficientStock.
type InsufficientStockError struct {
	Available int32
	Requested int32 // the negative delta that was refused, as a positive amount
}

func (e *InsufficientStockError) Error() string {
	return "insufficient stock: " + itoa(int64(e.Available)) + " available, " + itoa(int64(e.Requested)) + " requested"
}

// Unwrap makes errors.Is(err, ErrInsufficientStock) true.
func (e *InsufficientStockError) Unwrap() error { return ErrInsufficientStock }
