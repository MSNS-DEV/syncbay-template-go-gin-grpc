// Package auth checks write API keys and rate limits writes per key. It is shared by the REST and
// gRPC layers so both enforce the same rules.
package auth

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/config"
)

// Errors returned by Authorize.
var (
	ErrMissingKey  = errors.New("an API key is required for writes (Authorization: Bearer <key>)")
	ErrInvalidKey  = errors.New("invalid API key")
	ErrRateLimited = errors.New("write rate limit exceeded for this API key")
)

// RateLimitError says how long to wait.
type RateLimitError struct{ RetryAfter time.Duration }

func (e *RateLimitError) Error() string { return ErrRateLimited.Error() }

// Unwrap makes errors.Is(err, ErrRateLimited) true.
func (e *RateLimitError) Unwrap() error { return ErrRateLimited }

type entry struct {
	label  string
	digest [32]byte
}

// Guard validates keys and applies a token-bucket limit per key.
type Guard struct {
	keys    []entry
	perMin  float64
	burst   float64
	now     func() time.Time
	mu      sync.Mutex
	buckets map[string]*bucket // one per configured key, so bounded
}

type bucket struct {
	tokens float64
	at     time.Time
}

// NewGuard builds a Guard allowing perMinute writes per key (burst = perMinute, at least 1).
func NewGuard(keys []config.APIKey, perMinute int) *Guard {
	g := &Guard{perMin: float64(perMinute), burst: math.Max(1, float64(perMinute)), now: time.Now, buckets: map[string]*bucket{}}
	for _, k := range keys {
		g.keys = append(g.keys, entry{label: k.Label, digest: sha256.Sum256([]byte(k.Secret))})
	}
	return g
}

// SetClock replaces the time source (tests).
func (g *Guard) SetClock(now func() time.Time) { g.now = now }

// BearerToken extracts the token from an Authorization header value ("Bearer <token>").
func BearerToken(header string) string {
	scheme, token, ok := strings.Cut(strings.TrimSpace(header), " ")
	if !ok || !strings.EqualFold(scheme, "bearer") {
		return ""
	}
	return strings.TrimSpace(token)
}

// Identify returns the label of the key, comparing digests in constant time against every key.
func (g *Guard) Identify(key string) (string, error) {
	if key == "" {
		return "", ErrMissingKey
	}
	d := sha256.Sum256([]byte(key))
	label := ""
	for _, e := range g.keys {
		if subtle.ConstantTimeCompare(d[:], e.digest[:]) == 1 {
			label = e.label
		}
	}
	if label == "" {
		return "", ErrInvalidKey
	}
	return label, nil
}

// Authorize identifies the key and takes one write token from its bucket.
func (g *Guard) Authorize(key string) (string, error) {
	label, err := g.Identify(key)
	if err != nil {
		return "", err
	}
	if wait := g.take(label); wait > 0 {
		return label, &RateLimitError{RetryAfter: wait}
	}
	return label, nil
}

func (g *Guard) take(label string) time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	b, ok := g.buckets[label]
	if !ok {
		b = &bucket{tokens: g.burst, at: now}
		g.buckets[label] = b
	}
	rate := g.perMin / 60 // tokens per second
	b.tokens = math.Min(g.burst, b.tokens+now.Sub(b.at).Seconds()*rate)
	b.at = now
	if b.tokens >= 1 {
		b.tokens--
		return 0
	}
	return time.Duration((1 - b.tokens) / rate * float64(time.Second))
}
