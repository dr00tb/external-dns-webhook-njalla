package config

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func env(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

func TestDefaults(t *testing.T) {
	c, err := FromEnv(env(map[string]string{"NJALLA_API_TOKEN": "tok"}))
	if err != nil {
		t.Fatal(err)
	}
	if c.WebhookAddr != "localhost:8888" || c.HealthAddr != "0.0.0.0:8080" || c.DefaultTTL != 300 || c.DryRun || c.DomainFilter != nil {
		t.Errorf("unexpected defaults: %+v", c)
	}
}

func TestOverrides(t *testing.T) {
	c, err := FromEnv(env(map[string]string{
		"NJALLA_API_TOKEN": "tok", "DOMAIN_FILTER": "a.com, b.org,", "EXCLUDE_DOMAIN_FILTER": "x.a.com",
		"DRY_RUN": "true", "NJALLA_DEFAULT_TTL": "3600", "WEBHOOK_HOST": "::1", "WEBHOOK_PORT": "9000", "LOG_FORMAT": "json",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(c.DomainFilter, []string{"a.com", "b.org"}) || !slices.Equal(c.ExcludeDomain, []string{"x.a.com"}) ||
		!c.DryRun || c.DefaultTTL != 3600 || c.WebhookAddr != "[::1]:9000" || c.LogFormat != "json" {
		t.Errorf("unexpected config: %+v", c)
	}
}

func TestTokenFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte("filetok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := FromEnv(env(map[string]string{"NJALLA_API_TOKEN_FILE": path}))
	if err != nil || c.APIToken != "filetok" {
		t.Fatalf("c=%+v err=%v", c, err)
	}
}

func TestInvalid(t *testing.T) {
	for _, m := range []map[string]string{
		{},
		{"NJALLA_API_TOKEN": "tok", "DRY_RUN": "maybe"},
		{"NJALLA_API_TOKEN": "tok", "NJALLA_DEFAULT_TTL": "soon"},
		{"NJALLA_API_TOKEN": "tok", "LOG_FORMAT": "xml"},
	} {
		if _, err := FromEnv(env(m)); err == nil {
			t.Errorf("expected error for %v", m)
		}
	}
}
