package config

import (
	"strings"
	"testing"
)

func env(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

const key = "0123456789abcdef0123"

func TestLoadDefaults(t *testing.T) {
	cfg, err := Load(env(map[string]string{"DATABASE_URL": "postgres://x", "API_KEYS": key}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Port != 8080 || cfg.WriteRatePerMinute != 120 || cfg.DBMaxConns != 5 || cfg.SeedDemoData || !cfg.GRPCReflection {
		t.Fatalf("defaults: %+v", cfg)
	}
	if cfg.BrandName != "Syncbay" || cfg.BrandPrimary != "#06b6d4" {
		t.Fatalf("brand defaults: %+v", cfg)
	}
	if len(cfg.APIKeys) != 1 || cfg.APIKeys[0].Label != "key-1" || cfg.APIKeys[0].Secret != key {
		t.Fatalf("keys: %+v", cfg.APIKeys)
	}
}

func TestLoadReportsEveryProblem(t *testing.T) {
	_, err := Load(env(map[string]string{"PORT": "0", "BRAND_PRIMARY": "red", "SEED_DEMO_DATA": "maybe", "LOG_LEVEL": "loud", "BRAND_LOGO_URL": "ftp://x"}))
	if err == nil {
		t.Fatal("expected error")
	}
	for _, want := range []string{"DATABASE_URL", "API_KEYS", "PORT", "BRAND_PRIMARY", "SEED_DEMO_DATA", "LOG_LEVEL", "BRAND_LOGO_URL"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %s in %v", want, err)
		}
	}
}

func TestParseAPIKeys(t *testing.T) {
	keys, err := ParseAPIKeys(" ci:" + key + " , " + key + "XYZ,")
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 2 || keys[0].Label != "ci" || keys[1].Label != "key-2" || keys[1].Secret != key+"XYZ" {
		t.Fatalf("%+v", keys)
	}
	for _, bad := range []string{"", " , ", "short", key + "," + key, "a b:" + key, "x:" + key + ",x:" + key + "1"} {
		if _, err := ParseAPIKeys(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	// The error message never echoes the key itself.
	_, err = ParseAPIKeys("lbl:tooshortsecret")
	if err == nil || strings.Contains(err.Error(), "tooshortsecret") {
		t.Errorf("error leaks key: %v", err)
	}
}
