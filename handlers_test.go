package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	graphmail "github.com/CoreAdvisory/core-go-graphmail"
	"github.com/gin-gonic/gin"
)

type stubSender struct {
	messageID string
	sendErr   error
	checkErr  error
	gotBody   EmailBody
	sendCalls int
	gotEmail  string
}

func (s *stubSender) Send(ctx context.Context, body EmailBody) (string, error) {
	s.sendCalls++
	s.gotBody = body
	return s.messageID, s.sendErr
}

func (s *stubSender) Check(ctx context.Context, email string) error {
	s.gotEmail = email
	return s.checkErr
}

func newHandlerRouter(s sender) *gin.Engine {
	return newHandlerRouterWithConfig(testConfig(), s)
}

func newHandlerRouterWithConfig(cfg *Config, s sender) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/send", sendEmailHandler(cfg, s))
	r.GET("/check/:email", checkEmailHandler(s))
	r.GET("/health", healthHandler())
	r.GET("/health/", healthHandler())
	return r
}

func postSend(t *testing.T, r *gin.Engine, payload string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/send", strings.NewReader(payload))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestSendHandlerSuccess(t *testing.T) {
	s := &stubSender{messageID: "<mid@example.com>"}
	w := postSend(t, newHandlerRouter(s), `{"from":"a@example.com","to":["b@example.com"],"subject":"s","body":"<b>x</b>"}`)

	if w.Code != http.StatusOK {
		t.Fatalf("code = %d, body = %s", w.Code, w.Body.String())
	}

	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got["messageId"] != "<mid@example.com>" {
		t.Errorf("messageId = %v", got["messageId"])
	}
	if got["status"] != float64(1) {
		t.Errorf("status = %v, want 1", got["status"])
	}
	if s.gotBody.Subject != "s" {
		t.Errorf("handler passed through the wrong body: %+v", s.gotBody)
	}
}

func TestSendHandlerMalformedJSON(t *testing.T) {
	w := postSend(t, newHandlerRouter(&stubSender{}), `{"from":`)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("code = %d, want 400", w.Code)
	}
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if _, ok := got["error"]; !ok {
		t.Errorf("body = %s, want an error key", w.Body.String())
	}
}

func TestSendHandlerErrorStatuses(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"no sender", ErrNoSender, http.StatusBadRequest},
		{"no recipients", ErrNoRecipients, http.StatusBadRequest},
		{"bad base64", fmt.Errorf("%w: a.txt", ErrBadAttachment), http.StatusBadRequest},
		{"too large", fmt.Errorf("%w of 10 bytes", ErrTooLarge), http.StatusRequestEntityTooLarge},
		{"unknown mailbox", fmt.Errorf("%w: a@example.com", graphmail.ErrUserNotFound), http.StatusNotFound},
		{"graph failure", errors.New("error sending email: boom"), http.StatusInternalServerError},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newHandlerRouter(&stubSender{sendErr: c.err})
			w := postSend(t, r, `{"from":"a@example.com","to":["b@example.com"]}`)
			if w.Code != c.want {
				t.Errorf("code = %d, want %d (body %s)", w.Code, c.want, w.Body.String())
			}
		})
	}
}

func TestCheckHandler(t *testing.T) {
	r := newHandlerRouter(&stubSender{})
	req := httptest.NewRequest(http.MethodGet, "/check/a@example.com", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("code = %d, body = %s", w.Code, w.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got["message"] != "Email settings are correct" {
		t.Errorf("message = %v, want the emailService wording", got["message"])
	}

	r = newHandlerRouter(&stubSender{checkErr: fmt.Errorf("%w: a@example.com", graphmail.ErrUserNotFound)})
	req = httptest.NewRequest(http.MethodGet, "/check/a@example.com", nil)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusNotFound {
		t.Errorf("code = %d, want 404", w.Code)
	}
}

// TestCheckHandlerRejectsInjectionAddress covers the OData-filter hole: Gin
// unescapes path params, so %27 arrives as a quote, and the library builds
// "mail eq '<addr>'" without escaping. An address like a' or startswith(mail,'ceo
// would otherwise produce a valid filter and turn /check into a directory
// enumeration oracle.
func TestCheckHandlerRejectsInjectionAddress(t *testing.T) {
	cases := map[string]string{
		// Percent-encoded, which is how a client actually sends it; Gin hands
		// the handler the decoded quote.
		"escaped filter injection": "/check/a%27%20or%20startswith(mail,%27ceo",
		"raw quote":                "/check/a'%20or%20startswith(mail,'ceo",
		// A genuinely valid address that still breaks the unescaped filter.
		"valid but quoted address": "/check/o'brien@example.com",
		"not an address":           "/check/nonsense",
	}

	for name, path := range cases {
		t.Run(name, func(t *testing.T) {
			s := &stubSender{}
			req := httptest.NewRequest(http.MethodGet, path, nil)
			w := httptest.NewRecorder()
			newHandlerRouter(s).ServeHTTP(w, req)

			if w.Code != http.StatusBadRequest {
				t.Fatalf("code = %d, want 400 (body %s)", w.Code, w.Body.String())
			}

			var got map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if _, ok := got["error"]; !ok || len(got) != 1 {
				t.Errorf(`body = %s, want exactly {"error":...}`, w.Body.String())
			}
			if s.gotEmail != "" {
				t.Errorf("Check was called with %q; validation must run before any Graph call", s.gotEmail)
			}
		})
	}
}

// TestSendHandlerRejectsOversizedBody proves the body is capped before it is
// read into memory: BindJSON would otherwise buffer the whole thing.
func TestSendHandlerRejectsOversizedBody(t *testing.T) {
	cfg := testConfig()
	cfg.MaxAttachmentBytes = 1024 // so the body cap is 2048

	s := &stubSender{messageID: "<mid@example.com>"}
	payload := fmt.Sprintf(`{"from":"a@example.com","to":["b@example.com"],"body":%q}`, strings.Repeat("x", 8192))
	w := postSend(t, newHandlerRouterWithConfig(cfg, s), payload)

	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("code = %d, want 413 (body %s)", w.Code, w.Body.String())
	}
	if s.sendCalls != 0 {
		t.Errorf("sender was called %d times; an over-limit body must never reach the send path", s.sendCalls)
	}

	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if _, ok := got["error"]; !ok || len(got) != 1 {
		t.Errorf(`body = %s, want exactly {"error":...}`, w.Body.String())
	}
}

// TestSendHandlerAcceptsBodyUnderTheLimit guards against the cap being set so
// tight that a legitimate request with a full-size attachment is rejected.
func TestSendHandlerAcceptsBodyUnderTheLimit(t *testing.T) {
	cfg := testConfig()
	cfg.MaxAttachmentBytes = 1024

	s := &stubSender{messageID: "<mid@example.com>"}
	// 1024 decoded bytes of attachment, base64-inflated, plus the envelope.
	content := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("x"), 1024))
	payload := fmt.Sprintf(`{"from":"a@example.com","to":["b@example.com"],"attachments":[{"fileName":"a.bin","content":%q}]}`, content)

	w := postSend(t, newHandlerRouterWithConfig(cfg, s), payload)
	if w.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200 (body %s)", w.Code, w.Body.String())
	}
}

func TestHealthHandler(t *testing.T) {
	r := newHandlerRouter(&stubSender{})
	for _, path := range []string{"/health", "/health/"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Errorf("%s: code = %d, want 200", path, w.Code)
		}
	}
}
