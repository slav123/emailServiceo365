package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// TestRouterLeavesProbeEndpointsUngated locks in the route-registration order
// in newRouter: /health, /health/, and /metrics must stay reachable without
// credentials even when an API key is configured, because AWS App Runner's
// health probe cannot send custom headers. /send and /check/:email must stay
// gated.
func TestRouterLeavesProbeEndpointsUngated(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &Config{APIKey: "secret-key", MaxAttachmentBytes: 3145728}
	router, err := newRouter(cfg, &stubSender{messageID: "<mid@example.com>"})
	if err != nil {
		t.Fatalf("newRouter: %v", err)
	}

	get := func(path string, headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}

	post := func(path, body string, headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}

	for _, path := range []string{"/health", "/health/", "/metrics"} {
		if w := get(path, nil); w.Code != http.StatusOK {
			t.Errorf("%s with no credentials: code = %d, want 200", path, w.Code)
		}
	}

	if w := post("/send", `{"from":"a@example.com","to":["b@example.com"],"subject":"s","body":"b"}`, nil); w.Code != http.StatusUnauthorized {
		t.Errorf("POST /send with no credentials: code = %d, want 401", w.Code)
	}

	if w := get("/check/x@example.com", nil); w.Code != http.StatusUnauthorized {
		t.Errorf("GET /check/x@example.com with no credentials: code = %d, want 401", w.Code)
	}

	if w := post("/send", `{"from":"a@example.com","to":["b@example.com"],"subject":"s","body":"b"}`, map[string]string{"X-API-Key": "secret-key"}); w.Code == http.StatusUnauthorized {
		t.Errorf("POST /send with correct X-API-Key: code = %d, want not 401", w.Code)
	}
}
