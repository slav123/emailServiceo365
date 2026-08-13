package main

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	graphmail "github.com/CoreAdvisory/core-go-graphmail"
	"github.com/microsoftgraph/msgraph-sdk-go/models"
)

// userResolver and draftSender are the slices of *graphmail.Client this
// service uses. Naming them as interfaces keeps the send path testable without
// a tenant.
type userResolver interface {
	ResolveUserID(ctx context.Context, email string) (string, error)
}

type draftSender interface {
	SendViaDraft(ctx context.Context, userID string, msg models.Messageable) error
}

type cacheEntry struct {
	id      string
	expires time.Time
}

// graphSender turns an EmailBody into a Graph send, caching address-to-user-ID
// lookups so a repeat sender costs one Graph call instead of two.
type graphSender struct {
	resolver userResolver
	sender   draftSender
	cfg      *Config

	mu    sync.RWMutex
	cache map[string]cacheEntry
	now   func() time.Time
}

func newGraphSender(resolver userResolver, sender draftSender, cfg *Config) *graphSender {
	return &graphSender{
		resolver: resolver,
		sender:   sender,
		cfg:      cfg,
		cache:    make(map[string]cacheEntry),
		now:      time.Now,
	}
}

// Send validates the request, resolves the sender's mailbox, and sends the
// message as a draft so the returned Message-ID is the one the recipient sees.
func (g *graphSender) Send(ctx context.Context, body EmailBody) (string, error) {
	if err := body.validate(); err != nil {
		return "", err
	}

	atts, err := body.decodeAttachments(g.cfg.MaxAttachmentBytes)
	if err != nil {
		return "", err
	}

	_, fromAddr := parseEmail(body.From)

	userID, err := g.userID(ctx, fromAddr)
	if err != nil {
		return "", err
	}

	messageID := generateMessageID(fromAddr)

	if err := g.sender.SendViaDraft(ctx, userID, buildMessage(body, messageID, atts)); err != nil {
		return "", fmt.Errorf("error sending email: %w", err)
	}

	return messageID, nil
}

// Check reports whether the address resolves to a mailbox this app can see. It
// goes through parseEmail exactly as Send does, so both paths hand userID the
// same bare address and share one cache entry for it.
func (g *graphSender) Check(ctx context.Context, email string) error {
	_, addr := parseEmail(email)
	_, err := g.userID(ctx, addr)
	return err
}

// userID resolves an address to a Graph user ID, caching successes for
// UserCacheTTL. Failures are not cached, so a transient Graph error does not
// stick.
//
// The key is lowercased because Graph's "mail eq" filter is case-insensitive:
// a@x.com, A@x.com and a@X.com all resolve to the same mailbox, and keying on
// the raw caller string would let one mailbox mint unlimited entries. The cache
// never evicts, so its size must be bounded by real mailboxes, not by input.
func (g *graphSender) userID(ctx context.Context, email string) (string, error) {
	key := strings.ToLower(email)

	g.mu.RLock()
	entry, ok := g.cache[key]
	g.mu.RUnlock()
	if ok && g.now().Before(entry.expires) {
		return entry.id, nil
	}

	id, err := g.resolver.ResolveUserID(ctx, email)
	if err != nil {
		return "", err
	}

	g.mu.Lock()
	g.cache[key] = cacheEntry{id: id, expires: g.now().Add(g.cfg.UserCacheTTL)}
	g.mu.Unlock()

	return id, nil
}

// buildMessage maps the request onto a Graph message. The body is always sent
// as HTML, as emailService did.
func buildMessage(body EmailBody, messageID string, atts []graphmail.Attachment) models.Messageable {
	return graphmail.NewMessage(
		body.To,
		body.Subject,
		body.Body,
		true,
		graphmail.WithCC(body.CC),
		graphmail.WithBCC(body.BCC),
		graphmail.WithInternetMessageID(messageID),
		graphmail.WithAttachments(atts...),
	)
}
