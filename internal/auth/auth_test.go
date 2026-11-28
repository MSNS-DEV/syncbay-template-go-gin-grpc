package auth

import (
	"errors"
	"testing"
	"time"

	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/config"
)

func TestBearerToken(t *testing.T) {
	cases := map[string]string{"Bearer abc": "abc", "bearer  abc ": "abc", "Basic abc": "", "abc": "", "": ""}
	for in, want := range cases {
		if got := BearerToken(in); got != want {
			t.Errorf("BearerToken(%q) = %q", in, got)
		}
	}
}

func TestIdentify(t *testing.T) {
	g := NewGuard([]config.APIKey{{Label: "ci", Secret: "secret-one-0123456"}, {Label: "ops", Secret: "secret-two-0123456"}}, 10)
	if l, err := g.Identify("secret-two-0123456"); err != nil || l != "ops" {
		t.Fatalf("%q %v", l, err)
	}
	if _, err := g.Identify(""); !errors.Is(err, ErrMissingKey) {
		t.Errorf("missing: %v", err)
	}
	if _, err := g.Identify("secret-one-012345"); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("prefix accepted: %v", err)
	}
}

func TestRateLimitPerKey(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	g := NewGuard([]config.APIKey{{Label: "a", Secret: "aaaaaaaaaaaaaaaa"}, {Label: "b", Secret: "bbbbbbbbbbbbbbbb"}}, 3)
	g.SetClock(func() time.Time { return now })
	for i := range 3 {
		if _, err := g.Authorize("aaaaaaaaaaaaaaaa"); err != nil {
			t.Fatalf("write %d refused: %v", i, err)
		}
	}
	_, err := g.Authorize("aaaaaaaaaaaaaaaa")
	var rl *RateLimitError
	if !errors.As(err, &rl) || !errors.Is(err, ErrRateLimited) {
		t.Fatalf("4th write allowed: %v", err)
	}
	if rl.RetryAfter <= 0 || rl.RetryAfter > 20*time.Second {
		t.Errorf("retry after %v", rl.RetryAfter)
	}
	// Another key has its own bucket.
	if _, err := g.Authorize("bbbbbbbbbbbbbbbb"); err != nil {
		t.Errorf("key b limited by key a: %v", err)
	}
	// 3/min refills one token every 20 s.
	now = now.Add(20 * time.Second)
	if _, err := g.Authorize("aaaaaaaaaaaaaaaa"); err != nil {
		t.Errorf("not refilled: %v", err)
	}
	if _, err := g.Authorize("aaaaaaaaaaaaaaaa"); err == nil {
		t.Error("refilled more than one token")
	}
	// Invalid keys never consume or create buckets.
	if _, err := g.Authorize("nope-nope-nope-nope"); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("%v", err)
	}
}
