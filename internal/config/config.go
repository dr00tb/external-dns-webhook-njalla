// Package config reads the webhook's configuration from the environment.
package config

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
)

// Config is the webhook configuration.
type Config struct {
	APIToken      string
	DomainFilter  []string
	ExcludeDomain []string
	DefaultTTL    int
	DryRun        bool
	WebhookAddr   string
	HealthAddr    string
	LogLevel      string
	LogFormat     string
}

// FromEnv builds the configuration from environment variables, using lookup
// to read them (os.LookupEnv in production).
func FromEnv(lookup func(string) (string, bool)) (*Config, error) {
	get := func(key, def string) string {
		if v, ok := lookup(key); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
		return def
	}
	c := &Config{
		APIToken:      get("NJALLA_API_TOKEN", ""),
		DomainFilter:  splitList(get("DOMAIN_FILTER", "")),
		ExcludeDomain: splitList(get("EXCLUDE_DOMAIN_FILTER", "")),
		WebhookAddr:   net.JoinHostPort(get("WEBHOOK_HOST", "localhost"), get("WEBHOOK_PORT", "8888")),
		HealthAddr:    net.JoinHostPort(get("HEALTH_HOST", "0.0.0.0"), get("HEALTH_PORT", "8080")),
		LogLevel:      get("LOG_LEVEL", "info"),
		LogFormat:     get("LOG_FORMAT", "text"),
	}

	if file := get("NJALLA_API_TOKEN_FILE", ""); c.APIToken == "" && file != "" {
		b, err := os.ReadFile(file)
		if err != nil {
			return nil, fmt.Errorf("reading NJALLA_API_TOKEN_FILE: %w", err)
		}
		c.APIToken = strings.TrimSpace(string(b))
	}
	if c.APIToken == "" {
		return nil, errors.New("NJALLA_API_TOKEN (or NJALLA_API_TOKEN_FILE) must be set")
	}

	var err error
	if c.DefaultTTL, err = strconv.Atoi(get("NJALLA_DEFAULT_TTL", "300")); err != nil || c.DefaultTTL <= 0 {
		return nil, errors.New("NJALLA_DEFAULT_TTL must be a positive number of seconds")
	}
	if c.DryRun, err = strconv.ParseBool(get("DRY_RUN", "false")); err != nil {
		return nil, errors.New("DRY_RUN must be true or false")
	}
	if c.LogFormat != "text" && c.LogFormat != "json" {
		return nil, errors.New("LOG_FORMAT must be text or json")
	}
	return c, nil
}

func splitList(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}
