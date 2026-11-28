// Package config reads the service configuration from environment variables.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
)

// APIKey is one accepted write key. Label is what gets recorded and logged, never Secret.
type APIKey struct {
	Label  string
	Secret string
}

// Config is the complete runtime configuration.
type Config struct {
	DatabaseURL         string
	Port                int
	APIKeys             []APIKey
	WriteRatePerMinute  int
	SeedDemoData        bool
	GRPCReflection      bool
	DBMaxConns          int32
	LogLevel            slog.Level
	BrandName           string
	BrandLogoURL        string
	BrandPrimary        string
	ShutdownGraceSecond int
}

var (
	hexColour    = regexp.MustCompile(`^#(?:[0-9a-fA-F]{3}|[0-9a-fA-F]{6})$`)
	labelPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,31}$`)
)

// MinKeyLength is the shortest accepted API key.
const MinKeyLength = 16

// ParseAPIKeys parses API_KEYS: a comma-separated list of `key` or `label:key` entries.
func ParseAPIKeys(raw string) ([]APIKey, error) {
	var keys []APIKey
	seen := map[string]bool{}
	labels := map[string]bool{}
	for i, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		label, secret, hasLabel := strings.Cut(part, ":")
		if !hasLabel {
			label, secret = "key-"+strconv.Itoa(i+1), part
		}
		label, secret = strings.TrimSpace(label), strings.TrimSpace(secret)
		if !labelPattern.MatchString(label) {
			return nil, fmt.Errorf("API_KEYS entry %d: label must be 1-32 characters of letters, digits, '.', '_' or '-'", i+1)
		}
		if len(secret) < MinKeyLength || strings.ContainsAny(secret, " \t") {
			return nil, fmt.Errorf("API_KEYS entry %d (%s): key must be at least %d characters without spaces", i+1, label, MinKeyLength)
		}
		if seen[secret] {
			return nil, fmt.Errorf("API_KEYS entry %d (%s): duplicate key", i+1, label)
		}
		if labels[label] {
			return nil, fmt.Errorf("API_KEYS entry %d: duplicate label %q", i+1, label)
		}
		seen[secret], labels[label] = true, true
		keys = append(keys, APIKey{Label: label, Secret: secret})
	}
	if len(keys) == 0 {
		return nil, errors.New("API_KEYS is required: a comma-separated list of keys (each at least 16 characters, e.g. `openssl rand -hex 32`)")
	}
	return keys, nil
}

// Load reads the configuration from lookup (os.LookupEnv in production). It reports every problem
// at once so a misconfigured deploy fails with one clear message.
func Load(lookup func(string) (string, bool)) (Config, error) {
	get := func(key, def string) string {
		if v, ok := lookup(key); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
		return def
	}
	var problems []string
	cfg := Config{
		DatabaseURL:  get("DATABASE_URL", ""),
		BrandName:    get("BRAND_NAME", "Syncbay"),
		BrandLogoURL: get("BRAND_LOGO_URL", ""),
		BrandPrimary: get("BRAND_PRIMARY", "#06b6d4"),
	}
	if cfg.DatabaseURL == "" {
		problems = append(problems, "DATABASE_URL is required (e.g. postgres://user:pass@host:5432/db)")
	}
	keys, err := ParseAPIKeys(get("API_KEYS", ""))
	if err != nil {
		problems = append(problems, err.Error())
	}
	cfg.APIKeys = keys

	intVar := func(key string, def, min, max int) int {
		raw := get(key, strconv.Itoa(def))
		n, err := strconv.Atoi(raw)
		if err != nil || n < min || n > max {
			problems = append(problems, fmt.Sprintf("%s must be an integer between %d and %d (got %q)", key, min, max, raw))
			return def
		}
		return n
	}
	boolVar := func(key string, def bool) bool {
		switch strings.ToLower(get(key, strconv.FormatBool(def))) {
		case "1", "true", "yes", "on":
			return true
		case "0", "false", "no", "off":
			return false
		}
		problems = append(problems, key+" must be true or false")
		return def
	}
	cfg.Port = intVar("PORT", 8080, 1, 65535)
	cfg.WriteRatePerMinute = intVar("WRITE_RATE_LIMIT_PER_MINUTE", 120, 1, 1_000_000)
	cfg.DBMaxConns = int32(intVar("DB_MAX_CONNS", 5, 2, 100))
	cfg.ShutdownGraceSecond = intVar("SHUTDOWN_GRACE_SECONDS", 10, 1, 120)
	cfg.SeedDemoData = boolVar("SEED_DEMO_DATA", false)
	cfg.GRPCReflection = boolVar("GRPC_REFLECTION", true)

	if err := cfg.LogLevel.UnmarshalText([]byte(get("LOG_LEVEL", "info"))); err != nil {
		problems = append(problems, "LOG_LEVEL must be debug, info, warn or error")
	}
	if !hexColour.MatchString(cfg.BrandPrimary) {
		problems = append(problems, fmt.Sprintf("BRAND_PRIMARY must be a hex colour like #06b6d4 (got %q)", cfg.BrandPrimary))
	}
	if cfg.BrandLogoURL != "" {
		u, err := url.Parse(cfg.BrandLogoURL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			problems = append(problems, "BRAND_LOGO_URL must be an absolute http(s) URL")
		}
	}
	if len(cfg.BrandName) > 60 {
		problems = append(problems, "BRAND_NAME must be at most 60 characters")
	}
	if len(problems) > 0 {
		return cfg, errors.New("invalid configuration:\n  - " + strings.Join(problems, "\n  - "))
	}
	return cfg, nil
}

// FromEnv loads the configuration from the process environment.
func FromEnv() (Config, error) { return Load(os.LookupEnv) }
