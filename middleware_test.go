package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func newTestRouter(cfg *Config) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(accessControl(cfg))
	r.GET("/x", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": 1}) })
	return r
}

func doRequest(t *testing.T, r *gin.Engine, remoteAddr string, headers map[string]string) int {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	if remoteAddr != "" {
		req.RemoteAddr = remoteAddr
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w.Code
}

func TestAccessControlOpenWhenUnconfigured(t *testing.T) {
	r := newTestRouter(&Config{})
	if code := doRequest(t, r, "203.0.113.9:1234", nil); code != http.StatusOK {
		t.Errorf("code = %d, want 200 when neither API_KEY nor ALLOWED_SENDERS is set", code)
	}
}

func TestAccessControlAPIKey(t *testing.T) {
	r := newTestRouter(&Config{APIKey: "secret"})

	cases := []struct {
		name    string
		headers map[string]string
		want    int
	}{
		{"x-api-key", map[string]string{"X-API-Key": "secret"}, http.StatusOK},
		{"bearer", map[string]string{"Authorization": "Bearer secret"}, http.StatusOK},
		{"wrong key", map[string]string{"X-API-Key": "nope"}, http.StatusUnauthorized},
		{"wrong bearer", map[string]string{"Authorization": "Bearer nope"}, http.StatusUnauthorized},
		{"missing", nil, http.StatusUnauthorized},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if code := doRequest(t, r, "203.0.113.9:1234", c.headers); code != c.want {
				t.Errorf("code = %d, want %d", code, c.want)
			}
		})
	}
}

func TestAccessControlAPIKeyTakesPrecedenceOverIPList(t *testing.T) {
	nets, err := parseIPList("10.0.0.0/8")
	if err != nil {
		t.Fatalf("parseIPList: %v", err)
	}
	r := newTestRouter(&Config{APIKey: "secret", AllowedNets: nets})

	// An allowed IP without the key is still rejected.
	if code := doRequest(t, r, "10.1.2.3:1234", nil); code != http.StatusUnauthorized {
		t.Errorf("code = %d, want 401 — the key alone decides when it is set", code)
	}
	// A disallowed IP with the key is accepted.
	if code := doRequest(t, r, "203.0.113.9:1234", map[string]string{"X-API-Key": "secret"}); code != http.StatusOK {
		t.Errorf("code = %d, want 200", code)
	}
}

func TestAccessControlIPAllowlist(t *testing.T) {
	nets, err := parseIPList("10.0.0.0/8,2001:db8::/32")
	if err != nil {
		t.Fatalf("parseIPList: %v", err)
	}
	r := newTestRouter(&Config{AllowedNets: nets})

	cases := []struct {
		remoteAddr string
		want       int
	}{
		{"10.1.2.3:1234", http.StatusOK},
		{"203.0.113.9:1234", http.StatusForbidden},
		{"[2001:db8::5]:1234", http.StatusOK},
		{"[2001:dbff::5]:1234", http.StatusForbidden},
	}
	for _, c := range cases {
		if code := doRequest(t, r, c.remoteAddr, nil); code != c.want {
			t.Errorf("remoteAddr %s: code = %d, want %d", c.remoteAddr, code, c.want)
		}
	}
}
