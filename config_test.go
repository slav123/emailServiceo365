package main

import (
	"testing"
	"time"
)

func TestParseIPListAcceptsAddressesAndCIDRs(t *testing.T) {
	nets, err := parseIPList(" 203.0.113.7 , 10.0.0.0/8 ,2001:db8::1 ")
	if err != nil {
		t.Fatalf("parseIPList: %v", err)
	}
	if len(nets) != 3 {
		t.Fatalf("got %d prefixes, want 3", len(nets))
	}
	if got := nets[0].Bits(); got != 32 {
		t.Errorf("bare IPv4 became /%d, want /32", got)
	}
	if got := nets[1].Bits(); got != 8 {
		t.Errorf("CIDR became /%d, want /8", got)
	}
	if got := nets[2].Bits(); got != 128 {
		t.Errorf("bare IPv6 became /%d, want /128", got)
	}
}

func TestParseIPListRejectsGarbage(t *testing.T) {
	if _, err := parseIPList("10.0.0.0/8,not-an-ip"); err == nil {
		t.Error("expected an error for a malformed entry, so startup fails instead of failing open")
	}
}

func TestParseIPListEmpty(t *testing.T) {
	nets, err := parseIPList("  ")
	if err != nil {
		t.Fatalf("parseIPList: %v", err)
	}
	if len(nets) != 0 {
		t.Errorf("got %d prefixes, want 0", len(nets))
	}
}

func TestIPAllowed(t *testing.T) {
	nets, err := parseIPList("203.0.113.7,10.0.0.0/8,2001:db8::/32")
	if err != nil {
		t.Fatalf("parseIPList: %v", err)
	}
	cfg := &Config{AllowedNets: nets}

	cases := []struct {
		ip   string
		want bool
	}{
		{"203.0.113.7", true},
		{"203.0.113.8", false},
		{"10.1.2.3", true},
		{"11.1.2.3", false},
		{"2001:db8::5", true},
		{"2001:dbff::5", false},
		{"::ffff:10.1.2.3", true}, // IPv4-mapped IPv6 must match the v4 rule
		{"garbage", false},
		{"", false},
	}
	for _, c := range cases {
		if got := cfg.ipAllowed(c.ip); got != c.want {
			t.Errorf("ipAllowed(%q) = %v, want %v", c.ip, got, c.want)
		}
	}
}

// setRequiredEnv sets the Azure credentials and clears every optional
// variable, so the test does not inherit whatever the developer has exported.
func setRequiredEnv(t *testing.T) {
	t.Helper()
	t.Setenv("TENANT_ID", "tenant")
	t.Setenv("CLIENT_ID", "client")
	t.Setenv("CLIENT_SECRET", "secret")
	for _, k := range []string{"PORT", "API_KEY", "ALLOWED_SENDERS", "USER_CACHE_TTL", "MAX_ATTACHMENT_BYTES", "TRUSTED_PROXIES"} {
		t.Setenv(k, "")
	}
}

func TestLoadConfigDefaults(t *testing.T) {
	setRequiredEnv(t)

	cfg, err := loadConfig()
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.Port != "8090" {
		t.Errorf("Port = %q, want 8090", cfg.Port)
	}
	if cfg.UserCacheTTL != time.Hour {
		t.Errorf("UserCacheTTL = %v, want 1h", cfg.UserCacheTTL)
	}
	if cfg.MaxAttachmentBytes != 3145728 {
		t.Errorf("MaxAttachmentBytes = %d, want 3145728", cfg.MaxAttachmentBytes)
	}
	if len(cfg.TrustedProxies) != 2 {
		t.Errorf("TrustedProxies = %v, want two defaults", cfg.TrustedProxies)
	}
	if cfg.APIKey != "" || len(cfg.AllowedNets) != 0 {
		t.Error("access control should default to open")
	}
}

func TestLoadConfigOverrides(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("PORT", "9000")
	t.Setenv("API_KEY", "k")
	t.Setenv("ALLOWED_SENDERS", "10.0.0.0/8")
	t.Setenv("USER_CACHE_TTL", "5m")
	t.Setenv("MAX_ATTACHMENT_BYTES", "1024")
	t.Setenv("TRUSTED_PROXIES", "127.0.0.1")

	cfg, err := loadConfig()
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.Port != "9000" || cfg.APIKey != "k" {
		t.Errorf("overrides not applied: %+v", cfg)
	}
	if cfg.UserCacheTTL != 5*time.Minute {
		t.Errorf("UserCacheTTL = %v, want 5m", cfg.UserCacheTTL)
	}
	if cfg.MaxAttachmentBytes != 1024 {
		t.Errorf("MaxAttachmentBytes = %d, want 1024", cfg.MaxAttachmentBytes)
	}
	if len(cfg.AllowedNets) != 1 {
		t.Errorf("AllowedNets = %v, want one entry", cfg.AllowedNets)
	}
}

func TestLoadConfigRequiresAzureCredentials(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("CLIENT_ID", "")

	if _, err := loadConfig(); err == nil {
		t.Error("expected an error when CLIENT_ID is missing")
	}
}
