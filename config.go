package main

import (
	"fmt"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config holds every runtime setting. The service is stateless, so this is the
// whole of its configuration.
type Config struct {
	TenantID     string
	ClientID     string
	ClientSecret string
	Port         string

	// APIKey, when set, is required on every request and takes precedence over
	// AllowedNets.
	APIKey string
	// AllowedNets gates callers by IP when APIKey is unset. Empty means open.
	AllowedNets []netip.Prefix
	// TrustedProxies decides which hops may set X-Forwarded-For, and therefore
	// what ClientIP reports. It is load-bearing whenever AllowedNets is used.
	TrustedProxies []string

	UserCacheTTL       time.Duration
	MaxAttachmentBytes int
}

// loadConfig reads configuration from the environment, applying defaults. It
// fails when a required Azure credential is missing or a value is malformed,
// so the process exits at startup rather than at first request.
func loadConfig() (*Config, error) {
	cfg := &Config{
		TenantID:     os.Getenv("TENANT_ID"),
		ClientID:     os.Getenv("CLIENT_ID"),
		ClientSecret: os.Getenv("CLIENT_SECRET"),
		Port:         envOr("PORT", "8090"),
		APIKey:       os.Getenv("API_KEY"),
	}

	for name, value := range map[string]string{
		"TENANT_ID":     cfg.TenantID,
		"CLIENT_ID":     cfg.ClientID,
		"CLIENT_SECRET": cfg.ClientSecret,
	} {
		if value == "" {
			return nil, fmt.Errorf("%s is required", name)
		}
	}

	nets, err := parseIPList(os.Getenv("ALLOWED_SENDERS"))
	if err != nil {
		return nil, fmt.Errorf("ALLOWED_SENDERS: %w", err)
	}
	cfg.AllowedNets = nets

	cfg.TrustedProxies = splitList(envOr("TRUSTED_PROXIES", "127.0.0.1,10.0.0.0/8"))

	ttl, err := time.ParseDuration(envOr("USER_CACHE_TTL", "1h"))
	if err != nil {
		return nil, fmt.Errorf("USER_CACHE_TTL: %w", err)
	}
	cfg.UserCacheTTL = ttl

	maxBytes, err := strconv.Atoi(envOr("MAX_ATTACHMENT_BYTES", "3145728"))
	if err != nil {
		return nil, fmt.Errorf("MAX_ATTACHMENT_BYTES: %w", err)
	}
	cfg.MaxAttachmentBytes = maxBytes

	return cfg, nil
}

// parseIPList parses a comma-separated list of addresses and CIDR blocks. A
// bare address becomes a single-host prefix.
func parseIPList(s string) ([]netip.Prefix, error) {
	entries := splitList(s)
	out := make([]netip.Prefix, 0, len(entries))
	for _, e := range entries {
		if strings.Contains(e, "/") {
			p, err := netip.ParsePrefix(e)
			if err != nil {
				return nil, fmt.Errorf("invalid CIDR %q: %w", e, err)
			}
			out = append(out, p.Masked())
			continue
		}
		addr, err := netip.ParseAddr(e)
		if err != nil {
			return nil, fmt.Errorf("invalid address %q: %w", e, err)
		}
		addr = addr.Unmap()
		out = append(out, netip.PrefixFrom(addr, addr.BitLen()))
	}
	return out, nil
}

// ipAllowed reports whether the caller's IP matches the allowlist. An
// unparseable address is never allowed.
func (c *Config) ipAllowed(clientIP string) bool {
	addr, err := netip.ParseAddr(strings.TrimSpace(clientIP))
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	for _, p := range c.AllowedNets {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func splitList(s string) []string {
	out := []string{}
	for _, part := range strings.Split(s, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}
