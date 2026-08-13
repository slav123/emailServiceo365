package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	graphmail "github.com/CoreAdvisory/core-go-graphmail"
	"github.com/microsoftgraph/msgraph-sdk-go/models"
)

type fakeResolver struct {
	mu    sync.Mutex
	calls int
	id    string
	err   error
}

func (f *fakeResolver) ResolveUserID(ctx context.Context, email string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.id, f.err
}

type fakeSender struct {
	userID string
	msg    models.Messageable
	err    error
}

func (f *fakeSender) SendViaDraft(ctx context.Context, userID string, msg models.Messageable) error {
	f.userID = userID
	f.msg = msg
	return f.err
}

func testConfig() *Config {
	return &Config{UserCacheTTL: time.Hour, MaxAttachmentBytes: 3145728}
}

func TestBuildMessage(t *testing.T) {
	body := EmailBody{
		From:    "Sender <from@example.com>",
		To:      []string{"a@example.com", "Bob <b@example.com>"},
		CC:      []string{"cc@example.com"},
		BCC:     []string{"bcc@example.com"},
		Subject: "Test Email",
		Body:    "<b>hi</b>",
	}
	atts := []graphmail.Attachment{{Name: "a.txt", Content: []byte("x")}}

	msg := buildMessage(body, "<mid@example.com>", atts)

	if n := len(msg.GetToRecipients()); n != 2 {
		t.Errorf("to = %d, want 2", n)
	}
	if got := *msg.GetToRecipients()[1].GetEmailAddress().GetName(); got != "Bob" {
		t.Errorf("second recipient name = %q, want Bob", got)
	}
	if n := len(msg.GetCcRecipients()); n != 1 {
		t.Errorf("cc = %d, want 1", n)
	}
	if n := len(msg.GetBccRecipients()); n != 1 {
		t.Errorf("bcc = %d, want 1", n)
	}
	if got := *msg.GetSubject(); got != "Test Email" {
		t.Errorf("subject = %q", got)
	}
	if ct := msg.GetBody().GetContentType(); ct == nil || *ct != models.HTML_BODYTYPE {
		t.Error("body must be sent as HTML, as emailService always did")
	}
	if got := *msg.GetInternetMessageId(); got != "<mid@example.com>" {
		t.Errorf("internetMessageId = %q", got)
	}
	if n := len(msg.GetAttachments()); n != 1 {
		t.Errorf("attachments = %d, want 1", n)
	}
}

func TestSendReturnsMessageIDFromSenderDomain(t *testing.T) {
	g := newGraphSender(&fakeResolver{id: "user-1"}, &fakeSender{}, testConfig())

	id, err := g.Send(context.Background(), EmailBody{
		From: "Sender <from@example.com>",
		To:   []string{"a@example.com"},
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if !strings.HasSuffix(id, "@example.com>") || !strings.HasPrefix(id, "<") {
		t.Errorf("messageId = %q, want <hex@example.com>", id)
	}
}

func TestSendPassesResolvedUserIDAndMessageID(t *testing.T) {
	sender := &fakeSender{}
	g := newGraphSender(&fakeResolver{id: "user-1"}, sender, testConfig())

	id, err := g.Send(context.Background(), EmailBody{
		From: "from@example.com",
		To:   []string{"a@example.com"},
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if sender.userID != "user-1" {
		t.Errorf("userID = %q, want user-1", sender.userID)
	}
	if got := *sender.msg.GetInternetMessageId(); got != id {
		t.Errorf("sent message id %q does not match returned %q", got, id)
	}
}

func TestSendValidatesBeforeCallingGraph(t *testing.T) {
	resolver := &fakeResolver{id: "user-1"}
	g := newGraphSender(resolver, &fakeSender{}, testConfig())

	if _, err := g.Send(context.Background(), EmailBody{From: "a@example.com"}); !errors.Is(err, ErrNoRecipients) {
		t.Errorf("Send() = %v, want ErrNoRecipients", err)
	}
	if resolver.calls != 0 {
		t.Error("validation must run before any Graph call")
	}
}

func TestSendPropagatesUserNotFound(t *testing.T) {
	resolver := &fakeResolver{err: fmt.Errorf("%w: a@example.com", graphmail.ErrUserNotFound)}
	g := newGraphSender(resolver, &fakeSender{}, testConfig())

	_, err := g.Send(context.Background(), EmailBody{From: "a@example.com", To: []string{"b@example.com"}})
	if !errors.Is(err, graphmail.ErrUserNotFound) {
		t.Errorf("Send() = %v, want it to wrap ErrUserNotFound", err)
	}
}

func TestSendWrapsSendFailure(t *testing.T) {
	g := newGraphSender(&fakeResolver{id: "user-1"}, &fakeSender{err: errors.New("boom")}, testConfig())

	_, err := g.Send(context.Background(), EmailBody{From: "a@example.com", To: []string{"b@example.com"}})
	if err == nil || !strings.Contains(err.Error(), "error sending email") {
		t.Errorf("Send() = %v, want it wrapped with the emailService-compatible prefix", err)
	}
}

func TestSendEnforcesAttachmentLimit(t *testing.T) {
	cfg := testConfig()
	cfg.MaxAttachmentBytes = 5
	g := newGraphSender(&fakeResolver{id: "user-1"}, &fakeSender{}, cfg)

	_, err := g.Send(context.Background(), EmailBody{
		From:        "a@example.com",
		To:          []string{"b@example.com"},
		Attachments: []Attachment{{FileName: "a.txt", Content: "SGVsbG8gd29ybGQ="}},
	})
	if !errors.Is(err, ErrTooLarge) {
		t.Errorf("Send() = %v, want ErrTooLarge", err)
	}
}

func TestUserIDCacheAvoidsRepeatLookups(t *testing.T) {
	resolver := &fakeResolver{id: "user-1"}
	g := newGraphSender(resolver, &fakeSender{}, testConfig())
	body := EmailBody{From: "a@example.com", To: []string{"b@example.com"}}

	for i := 0; i < 3; i++ {
		if _, err := g.Send(context.Background(), body); err != nil {
			t.Fatalf("Send: %v", err)
		}
	}
	if resolver.calls != 1 {
		t.Errorf("resolver called %d times, want 1", resolver.calls)
	}
}

// TestUserIDCacheIsCaseInsensitive locks in the cache key normalisation. Graph's
// "mail eq" filter is case-insensitive, so every case variant of one address
// resolves to the same mailbox; keying on the raw caller string would let a
// single mailbox mint unlimited entries in a cache that never evicts.
func TestUserIDCacheIsCaseInsensitive(t *testing.T) {
	resolver := &fakeResolver{id: "user-1"}
	g := newGraphSender(resolver, &fakeSender{}, testConfig())

	for _, from := range []string{"A@X.com", "a@x.com", "a@X.com"} {
		if _, err := g.Send(context.Background(), EmailBody{From: from, To: []string{"b@example.com"}}); err != nil {
			t.Fatalf("Send(from=%q): %v", from, err)
		}
	}

	if resolver.calls != 1 {
		t.Errorf("resolver called %d times, want 1 — case-only variants must share one cache entry", resolver.calls)
	}
}

// TestCheckSharesTheCacheWithSend covers the other half: Check must run the
// same parseEmail + lowercase normalisation Send does, or /check/Bob <b@x.com>
// reaches Graph as the whole string and misses the entry Send populated.
func TestCheckSharesTheCacheWithSend(t *testing.T) {
	resolver := &fakeResolver{id: "user-1"}
	g := newGraphSender(resolver, &fakeSender{}, testConfig())

	if _, err := g.Send(context.Background(), EmailBody{From: "a@x.com", To: []string{"b@example.com"}}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if err := g.Check(context.Background(), "Bob <A@X.com>"); err != nil {
		t.Fatalf("Check: %v", err)
	}

	if resolver.calls != 1 {
		t.Errorf("resolver called %d times, want 1 — Check must normalise as Send does", resolver.calls)
	}
}

func TestUserIDCacheExpires(t *testing.T) {
	resolver := &fakeResolver{id: "user-1"}
	cfg := testConfig()
	cfg.UserCacheTTL = time.Hour
	g := newGraphSender(resolver, &fakeSender{}, cfg)

	now := time.Now()
	g.now = func() time.Time { return now }

	body := EmailBody{From: "a@example.com", To: []string{"b@example.com"}}
	if _, err := g.Send(context.Background(), body); err != nil {
		t.Fatalf("Send: %v", err)
	}

	now = now.Add(2 * time.Hour)
	if _, err := g.Send(context.Background(), body); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if resolver.calls != 2 {
		t.Errorf("resolver called %d times, want 2 after expiry", resolver.calls)
	}
}

func TestUserIDCacheDoesNotCacheFailures(t *testing.T) {
	resolver := &fakeResolver{err: errors.New("transient")}
	g := newGraphSender(resolver, &fakeSender{}, testConfig())
	body := EmailBody{From: "a@example.com", To: []string{"b@example.com"}}

	_, _ = g.Send(context.Background(), body)
	_, _ = g.Send(context.Background(), body)

	if resolver.calls != 2 {
		t.Errorf("resolver called %d times, want 2 — failures must not be cached", resolver.calls)
	}
}

func TestCheck(t *testing.T) {
	g := newGraphSender(&fakeResolver{id: "user-1"}, &fakeSender{}, testConfig())
	if err := g.Check(context.Background(), "a@example.com"); err != nil {
		t.Errorf("Check: %v", err)
	}

	g = newGraphSender(&fakeResolver{err: fmt.Errorf("%w: a@example.com", graphmail.ErrUserNotFound)}, &fakeSender{}, testConfig())
	if err := g.Check(context.Background(), "a@example.com"); !errors.Is(err, graphmail.ErrUserNotFound) {
		t.Errorf("Check() = %v, want ErrUserNotFound", err)
	}
}
