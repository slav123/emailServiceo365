# emailServiceo365 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Build a REST service that sends email as Microsoft 365 users via Graph, exposing the same API as `github.com/slav123/emailService` so callers switch by changing a URL.

**Architecture:** Two repositories. `core-go-graphmail` (an existing library at `/Users/slav/go/src/github.com/CoreAdvisory/core-go-graphmail`) gains attachments, message options, draft-then-send and a token `Ping`, then is published to GitHub. `emailServiceo365` is a new stateless Gin service that wraps it, holding only policy: HTTP shape, validation, access control and a user-ID cache.

**Tech Stack:** Go 1.25+, `msgraph-sdk-go` v1.99.0, `gin-gonic/gin`, `prometheus/client_golang`. No database.

**Spec:** `docs/superpowers/specs/2026-08-12-emailserviceo365-design.md`

## Global Constraints

- Go version floor is `1.25.0` — the library's `go.mod` already declares it. Docker builds use `golang:1.25-alpine`.
- The Graph SDK is pinned at `github.com/microsoftgraph/msgraph-sdk-go v1.99.0`. Every API used in this plan was verified against that version; do not upgrade it as part of this work.
- Library additions must be **source-compatible**: existing callers (`core-go-migrate`) must keep compiling. Adding variadic parameters is allowed; changing existing signatures is not.
- The service's `POST /send` request and response JSON must stay byte-compatible with `emailService`. Response on success is exactly `{"status":1,"messageId":"<...>"}`; every error is exactly `{"error":"<message>"}`.
- Never commit `example/.env` or any file containing a client secret.
- Tests must not make network calls. Graph interaction is verified manually via the documented curl flow.
- All library files are `package graphmail`; all service files are `package main`.

## File Structure

**Library — `/Users/slav/go/src/github.com/CoreAdvisory/core-go-graphmail`**

| File | Responsibility |
| --- | --- |
| `recipients.go` (create) | `parseAddress`, `recipients` — moved out of `sendmail.go` and taught display names |
| `attachments.go` (create) | Public `Attachment` type, `fileAttachments` builder |
| `drafts.go` (create) | `CreateDraft`, `SendDraft`, `SendViaDraft` |
| `sendmail.go` (modify) | `MessageOption` and the `With*` options; `NewMessage` gains variadic options |
| `client.go` (modify) | `Ping` |
| `users.go` (modify) | Exported `ErrUserNotFound` sentinel |

**Service — `/Users/slav/go/src/github.com/slav123/emailServiceo365`**

| File | Responsibility |
| --- | --- |
| `helpers.go` | `parseEmail`, `generateMessageID` |
| `config.go` | `Config`, env parsing, IP-list parsing and matching |
| `emails.go` | Wire types (`EmailBody`, `Attachment`), sentinel errors, validation, attachment decoding |
| `graph.go` | `graphSender`: user-ID cache, `buildMessage`, `Send`, `Check` |
| `middleware.go` | Access control: API key, else caller-IP allowlist |
| `handlers.go` | Gin handlers, error→status mapping |
| `main.go` | Config load, client init, router wiring |

---

# Part 1 — Library

All Part 1 tasks run in `/Users/slav/go/src/github.com/CoreAdvisory/core-go-graphmail`.

---

### Task 1: Recipient display-name parsing

The existing `recipients` helper sets `emailAddress.address` to whatever string it receives, so `"Bob <b@example.com>"` reaches Graph as one malformed address. Split it into name and address.

**Files:**
- Create: `recipients.go`
- Create: `recipients_test.go`
- Modify: `sendmail.go` (delete the old `recipients` function, lines 66-79)

**Interfaces:**
- Consumes: nothing.
- Produces: `parseAddress(s string) (name, addr string)` and `recipients(addrs []string) []models.Recipientable`, both unexported, used by Tasks 2 and 3.

- [ ] **Step 1: Write the failing test**

Create `recipients_test.go`:

```go
package graphmail

import "testing"

func TestParseAddress(t *testing.T) {
	tests := []struct {
		in       string
		wantName string
		wantAddr string
	}{
		{"a@example.com", "", "a@example.com"},
		{"  a@example.com  ", "", "a@example.com"},
		{"Someone Else <a@example.com>", "Someone Else", "a@example.com"},
		{`"Someone Else" <a@example.com>`, "Someone Else", "a@example.com"},
		{"<a@example.com>", "", "a@example.com"},
		{"", "", ""},
		{"   ", "", ""},
	}
	for _, tt := range tests {
		name, addr := parseAddress(tt.in)
		if name != tt.wantName || addr != tt.wantAddr {
			t.Errorf("parseAddress(%q) = (%q, %q), want (%q, %q)",
				tt.in, name, addr, tt.wantName, tt.wantAddr)
		}
	}
}

func TestRecipientsSetsNameAndAddress(t *testing.T) {
	out := recipients([]string{"a@example.com", "Bob <b@example.com>", "", "   "})

	if len(out) != 2 {
		t.Fatalf("got %d recipients, want 2 (empty entries must be dropped)", len(out))
	}

	first := out[0].GetEmailAddress()
	if got := derefOr(first.GetAddress(), ""); got != "a@example.com" {
		t.Errorf("first address = %q, want a@example.com", got)
	}
	if first.GetName() != nil {
		t.Errorf("first name = %q, want unset for a bare address", *first.GetName())
	}

	second := out[1].GetEmailAddress()
	if got := derefOr(second.GetAddress(), ""); got != "b@example.com" {
		t.Errorf("second address = %q, want b@example.com", got)
	}
	if got := derefOr(second.GetName(), ""); got != "Bob" {
		t.Errorf("second name = %q, want Bob", got)
	}
}
```

- [ ] **Step 2: Run the test to verify it fails**

Run: `go test ./... -run 'TestParseAddress|TestRecipientsSetsNameAndAddress' -v`
Expected: FAIL — `undefined: parseAddress`.

- [ ] **Step 3: Create `recipients.go`**

```go
package graphmail

import (
	"strings"

	"github.com/microsoftgraph/msgraph-sdk-go/models"
)

// parseAddress splits "Name <addr@example.com>" into its display name and
// address. A bare address yields an empty name. Surrounding double quotes are
// stripped from the name because Graph carries it as a separate field, unlike
// SMTP where the quotes belong in the header.
func parseAddress(s string) (name, addr string) {
	s = strings.TrimSpace(s)
	open := strings.LastIndex(s, "<")
	closing := strings.LastIndex(s, ">")
	if open == -1 || closing == -1 || closing < open {
		return "", s
	}
	name = strings.Trim(strings.TrimSpace(s[:open]), `"`)
	return name, strings.TrimSpace(s[open+1 : closing])
}

// recipients converts address strings into Graph recipients. Each entry may be
// a bare address or the "Name <addr>" form; entries with no address are
// dropped.
func recipients(addrs []string) []models.Recipientable {
	out := make([]models.Recipientable, 0, len(addrs))
	for _, a := range addrs {
		name, addr := parseAddress(a)
		if addr == "" {
			continue
		}
		ea := models.NewEmailAddress()
		ea.SetAddress(&addr)
		if name != "" {
			ea.SetName(&name)
		}
		r := models.NewRecipient()
		r.SetEmailAddress(ea)
		out = append(out, r)
	}
	return out
}
```

- [ ] **Step 4: Delete the old helper from `sendmail.go`**

Remove this function entirely (it is the last function in the file) — `recipients.go` replaces it:

```go
func recipients(addrs []string) []models.Recipientable {
	out := make([]models.Recipientable, 0, len(addrs))
	for _, a := range addrs {
		if a == "" {
			continue
		}
		r := models.NewRecipient()
		ea := models.NewEmailAddress()
		ea.SetAddress(&a)
		r.SetEmailAddress(ea)
		out = append(out, r)
	}
	return out
}
```

- [ ] **Step 5: Run the tests to verify they pass**

Run: `go test ./... && go vet ./...`
Expected: PASS, no vet output.

- [ ] **Step 6: Commit**

```bash
git add recipients.go recipients_test.go sendmail.go
git commit -m "Parse display names in recipient addresses"
```

(If `git add` fails because the repository does not exist yet, run Task 5 Step 1 first, then return here.)

---

### Task 2: Attachments

**Files:**
- Create: `attachments.go`
- Create: `attachments_test.go`

**Interfaces:**
- Consumes: nothing.
- Produces: exported `Attachment` struct with fields `Name string`, `ContentType string`, `Content []byte`, `Inline bool`, `ContentID string`; and `fileAttachments(atts []Attachment) []models.Attachmentable` (unexported), used by Task 3's `WithAttachments`.

- [ ] **Step 1: Write the failing test**

Create `attachments_test.go`:

```go
package graphmail

import (
	"bytes"
	"testing"

	"github.com/microsoftgraph/msgraph-sdk-go/models"
)

func TestFileAttachmentsRegular(t *testing.T) {
	out := fileAttachments([]Attachment{{
		Name:        "report.pdf",
		ContentType: "application/pdf",
		Content:     []byte("hello world"),
	}})

	if len(out) != 1 {
		t.Fatalf("got %d attachments, want 1", len(out))
	}
	fa, ok := out[0].(*models.FileAttachment)
	if !ok {
		t.Fatalf("got %T, want *models.FileAttachment", out[0])
	}
	// Graph rejects the request without this discriminator.
	if got := derefOr(fa.GetOdataType(), ""); got != "#microsoft.graph.fileAttachment" {
		t.Errorf("odata type = %q", got)
	}
	if got := derefOr(fa.GetName(), ""); got != "report.pdf" {
		t.Errorf("name = %q", got)
	}
	if got := derefOr(fa.GetContentType(), ""); got != "application/pdf" {
		t.Errorf("content type = %q", got)
	}
	if !bytes.Equal(fa.GetContentBytes(), []byte("hello world")) {
		t.Errorf("content bytes = %q", fa.GetContentBytes())
	}
	if fa.GetIsInline() == nil || *fa.GetIsInline() {
		t.Error("isInline should be false")
	}
	if fa.GetContentId() != nil {
		t.Errorf("contentId = %q, want unset for a non-inline attachment", *fa.GetContentId())
	}
}

func TestFileAttachmentsInlineDefaultsContentIDToName(t *testing.T) {
	out := fileAttachments([]Attachment{
		{Name: "logo.png", ContentType: "image/png", Content: []byte("x"), Inline: true},
		{Name: "photo.png", ContentType: "image/png", Content: []byte("y"), Inline: true, ContentID: "custom-cid"},
	})

	if len(out) != 2 {
		t.Fatalf("got %d attachments, want 2", len(out))
	}

	first := out[0].(*models.FileAttachment)
	if first.GetIsInline() == nil || !*first.GetIsInline() {
		t.Error("isInline should be true")
	}
	// go-simple-mail used the filename as the Content-ID, so existing HTML
	// bodies reference cid:logo.png.
	if got := derefOr(first.GetContentId(), ""); got != "logo.png" {
		t.Errorf("contentId = %q, want it to default to the file name", got)
	}

	second := out[1].(*models.FileAttachment)
	if got := derefOr(second.GetContentId(), ""); got != "custom-cid" {
		t.Errorf("contentId = %q, want the explicit value", got)
	}
}
```

- [ ] **Step 2: Run the test to verify it fails**

Run: `go test ./... -run TestFileAttachments -v`
Expected: FAIL — `undefined: fileAttachments`.

- [ ] **Step 3: Create `attachments.go`**

```go
package graphmail

import "github.com/microsoftgraph/msgraph-sdk-go/models"

// Attachment is a file to attach to an outgoing message. Content holds raw
// bytes; the Graph SDK base64-encodes them during serialisation.
type Attachment struct {
	Name        string
	ContentType string
	Content     []byte
	// Inline places the part in the message body rather than attaching it, so
	// an HTML body can reference it as cid:<ContentID>.
	Inline bool
	// ContentID is the cid: target. It defaults to Name when Inline is set.
	ContentID string
}

// fileAttachments converts attachments into Graph fileAttachment parts.
func fileAttachments(atts []Attachment) []models.Attachmentable {
	out := make([]models.Attachmentable, 0, len(atts))
	for _, a := range atts {
		fa := models.NewFileAttachment() // sets @odata.type
		name := a.Name
		fa.SetName(&name)
		if a.ContentType != "" {
			ct := a.ContentType
			fa.SetContentType(&ct)
		}
		fa.SetContentBytes(a.Content)

		inline := a.Inline
		fa.SetIsInline(&inline)

		cid := a.ContentID
		if cid == "" && a.Inline {
			cid = a.Name
		}
		if cid != "" {
			fa.SetContentId(&cid)
		}

		out = append(out, fa)
	}
	return out
}
```

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test ./... && go vet ./...`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add attachments.go attachments_test.go
git commit -m "Add file attachment support"
```

---

### Task 3: Message options

**Files:**
- Modify: `sendmail.go` (rewrite `NewMessage` and `NewMessageWithCC`, add options)
- Create: `sendmail_test.go`

**Interfaces:**
- Consumes: `recipients` (Task 1), `Attachment` and `fileAttachments` (Task 2).
- Produces:
  - `type MessageOption func(models.Messageable)`
  - `NewMessage(to []string, subject, body string, isHTML bool, opts ...MessageOption) models.Messageable`
  - `WithCC(cc []string) MessageOption`, `WithBCC(bcc []string) MessageOption`, `WithAttachments(atts ...Attachment) MessageOption`, `WithInternetMessageID(id string) MessageOption`, `WithFrom(addr, name string) MessageOption`
  - `NewMessageWithCC` keeps its existing signature.

  The service (Task 9) calls exactly these.

- [ ] **Step 1: Write the failing test**

Create `sendmail_test.go`:

```go
package graphmail

import (
	"testing"

	"github.com/microsoftgraph/msgraph-sdk-go/models"
)

func TestNewMessageWithAllOptions(t *testing.T) {
	msg := NewMessage(
		[]string{"to@example.com"},
		"Subject",
		"<b>body</b>",
		true,
		WithCC([]string{"Carol <cc@example.com>"}),
		WithBCC([]string{"bcc@example.com"}),
		WithInternetMessageID("<abc@example.com>"),
		WithAttachments(Attachment{Name: "a.txt", Content: []byte("x")}),
		WithFrom("from@example.com", "Sender"),
	)

	if got := derefOr(msg.GetSubject(), ""); got != "Subject" {
		t.Errorf("subject = %q", got)
	}
	if got := derefOr(msg.GetBody().GetContent(), ""); got != "<b>body</b>" {
		t.Errorf("body = %q", got)
	}
	if ct := msg.GetBody().GetContentType(); ct == nil || *ct != models.HTML_BODYTYPE {
		t.Error("body content type should be HTML")
	}
	if n := len(msg.GetToRecipients()); n != 1 {
		t.Errorf("to recipients = %d, want 1", n)
	}
	if n := len(msg.GetCcRecipients()); n != 1 {
		t.Errorf("cc recipients = %d, want 1", n)
	}
	if got := derefOr(msg.GetCcRecipients()[0].GetEmailAddress().GetName(), ""); got != "Carol" {
		t.Errorf("cc name = %q, want Carol", got)
	}
	if n := len(msg.GetBccRecipients()); n != 1 {
		t.Errorf("bcc recipients = %d, want 1", n)
	}
	if got := derefOr(msg.GetInternetMessageId(), ""); got != "<abc@example.com>" {
		t.Errorf("internetMessageId = %q", got)
	}
	if n := len(msg.GetAttachments()); n != 1 {
		t.Errorf("attachments = %d, want 1", n)
	}
	if got := derefOr(msg.GetFrom().GetEmailAddress().GetAddress(), ""); got != "from@example.com" {
		t.Errorf("from = %q", got)
	}
}

func TestNewMessageWithoutOptionsLeavesFieldsUnset(t *testing.T) {
	msg := NewMessage([]string{"to@example.com"}, "s", "b", false)

	if ct := msg.GetBody().GetContentType(); ct == nil || *ct != models.TEXT_BODYTYPE {
		t.Error("body content type should be text")
	}
	if msg.GetCcRecipients() != nil {
		t.Error("cc should be unset")
	}
	if msg.GetInternetMessageId() != nil {
		t.Error("internetMessageId should be unset")
	}
	if msg.GetAttachments() != nil {
		t.Error("attachments should be unset")
	}
}

func TestNewMessageWithCCStillWorks(t *testing.T) {
	msg := NewMessageWithCC(
		[]string{"to@example.com"},
		[]string{"cc@example.com"},
		[]string{"bcc@example.com"},
		"s", "b", false,
	)

	if n := len(msg.GetCcRecipients()); n != 1 {
		t.Errorf("cc recipients = %d, want 1", n)
	}
	if n := len(msg.GetBccRecipients()); n != 1 {
		t.Errorf("bcc recipients = %d, want 1", n)
	}
}
```

- [ ] **Step 2: Run the test to verify it fails**

Run: `go test ./... -run TestNewMessage -v`
Expected: FAIL — `undefined: WithCC`.

- [ ] **Step 3: Rewrite the message builders in `sendmail.go`**

Replace `NewMessage` and `NewMessageWithCC` (keep the `SendMail` method above them untouched) with:

```go
// MessageOption customises a message built by NewMessage.
type MessageOption func(models.Messageable)

// WithCC adds carbon-copy recipients. Each entry may be a bare address or the
// "Name <addr>" form.
func WithCC(cc []string) MessageOption {
	return func(m models.Messageable) {
		if len(cc) > 0 {
			m.SetCcRecipients(recipients(cc))
		}
	}
}

// WithBCC adds blind carbon-copy recipients.
func WithBCC(bcc []string) MessageOption {
	return func(m models.Messageable) {
		if len(bcc) > 0 {
			m.SetBccRecipients(recipients(bcc))
		}
	}
}

// WithAttachments attaches files to the message. Graph caps the whole request
// at 4 MB, so callers should limit total attachment size; larger files need an
// upload session, which this package does not implement.
func WithAttachments(atts ...Attachment) MessageOption {
	return func(m models.Messageable) {
		if len(atts) > 0 {
			m.SetAttachments(fileAttachments(atts))
		}
	}
}

// WithInternetMessageID sets the RFC 2822 Message-ID. Graph only honours this
// when the message is created as a draft and then sent, i.e. via SendViaDraft;
// the sendMail action ignores it.
func WithInternetMessageID(id string) MessageOption {
	return func(m models.Messageable) {
		if id != "" {
			m.SetInternetMessageId(&id)
		}
	}
}

// WithFrom sets the From address. Exchange overrides this with the sending
// mailbox unless the app has SendAs rights for the address.
func WithFrom(addr, name string) MessageOption {
	return func(m models.Messageable) {
		if addr == "" {
			return
		}
		ea := models.NewEmailAddress()
		ea.SetAddress(&addr)
		if name != "" {
			ea.SetName(&name)
		}
		r := models.NewRecipient()
		r.SetEmailAddress(ea)
		m.SetFrom(r)
	}
}

// NewMessage builds a Graph message with the given recipients, subject and
// body, then applies any options.
//
// Pass isHTML=true for an HTML body, false for plain text.
func NewMessage(to []string, subject, body string, isHTML bool, opts ...MessageOption) models.Messageable {
	msg := models.NewMessage()
	if subject != "" {
		msg.SetSubject(&subject)
	}

	itemBody := models.NewItemBody()
	contentType := models.TEXT_BODYTYPE
	if isHTML {
		contentType = models.HTML_BODYTYPE
	}
	itemBody.SetContentType(&contentType)
	itemBody.SetContent(&body)
	msg.SetBody(itemBody)

	if len(to) > 0 {
		msg.SetToRecipients(recipients(to))
	}

	for _, opt := range opts {
		opt(msg)
	}

	return msg
}

// NewMessageWithCC builds a message with to, cc, and optionally bcc recipients.
//
// Deprecated: use NewMessage with WithCC and WithBCC.
func NewMessageWithCC(to, cc, bcc []string, subject, body string, isHTML bool) models.Messageable {
	return NewMessage(to, subject, body, isHTML, WithCC(cc), WithBCC(bcc))
}
```

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test ./... && go vet ./...`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add sendmail.go sendmail_test.go
git commit -m "Add functional options to NewMessage"
```

---

### Task 4: Drafts, Ping, and a typed not-found error

Graph's `sendMail` action returns no identifier and ignores `internetMessageId`. Creating a draft and then sending it does both. This task has no unit tests — every function is a thin wrapper over a network call, and the constraint forbids network tests. It is verified by compilation, `go vet`, and the manual run in Task 5.

**Files:**
- Create: `drafts.go`
- Modify: `client.go` (add `Ping`)
- Modify: `users.go` (add `ErrUserNotFound`, wrap it in `ResolveUserID`)
- Modify: `example/main.go` (exercise the new API)

**Interfaces:**
- Consumes: `graphError` and `derefOr` from `errors.go`, `c.token` from `mime.go`.
- Produces, all used by the service in Task 9 and Task 12:
  - `func (c *Client) CreateDraft(ctx context.Context, userID string, msg models.Messageable) (string, error)`
  - `func (c *Client) SendDraft(ctx context.Context, userID, msgID string) error`
  - `func (c *Client) SendViaDraft(ctx context.Context, userID string, msg models.Messageable) error`
  - `func (c *Client) Ping(ctx context.Context) error`
  - `var ErrUserNotFound = errors.New("user not found")`

- [ ] **Step 1: Create `drafts.go`**

```go
package graphmail

import (
	"context"
	"fmt"

	"github.com/microsoftgraph/msgraph-sdk-go/models"
)

// CreateDraft creates a message in the user's Drafts folder and returns its
// Graph ID. Unlike the sendMail action, a draft honours a caller-supplied
// internetMessageId (see WithInternetMessageID).
//
// Required permission: Mail.ReadWrite (Application).
func (c *Client) CreateDraft(ctx context.Context, userID string, msg models.Messageable) (string, error) {
	out, err := c.svc.Users().ByUserId(userID).Messages().Post(ctx, msg, nil)
	if err != nil {
		return "", graphError(fmt.Sprintf("create draft for user %s", userID), err)
	}
	id := derefOr(out.GetId(), "")
	if id == "" {
		return "", fmt.Errorf("create draft for user %s: empty message id", userID)
	}
	return id, nil
}

// SendDraft sends a previously created draft. Exchange moves it to the user's
// Sent Items folder, so no separate save step is needed.
//
// Required permission: Mail.Send (Application).
func (c *Client) SendDraft(ctx context.Context, userID, msgID string) error {
	if err := c.svc.Users().ByUserId(userID).Messages().ByMessageId(msgID).Send().Post(ctx, nil); err != nil {
		return graphError(fmt.Sprintf("send draft %s as user %s", msgID, userID), err)
	}
	return nil
}

// SendViaDraft creates a draft and immediately sends it. Prefer it over
// SendMail when the caller needs to control the Message-ID; it costs two Graph
// calls instead of one.
func (c *Client) SendViaDraft(ctx context.Context, userID string, msg models.Messageable) error {
	msgID, err := c.CreateDraft(ctx, userID, msg)
	if err != nil {
		return err
	}
	return c.SendDraft(ctx, userID, msgID)
}
```

- [ ] **Step 2: Add `Ping` to `client.go`**

Append to the end of the file, and add `"context"` to its imports:

```go
// Ping acquires an access token, verifying that the tenant, client ID and
// secret are usable without sending anything. NewClient itself performs no
// network I/O, so bad credentials would otherwise surface on first use.
func (c *Client) Ping(ctx context.Context) error {
	if _, err := c.token(ctx); err != nil {
		return fmt.Errorf("acquire token: %w", err)
	}
	return nil
}
```

- [ ] **Step 3: Give `ResolveUserID` a typed not-found error**

In `users.go`, add `"errors"` to the imports and this sentinel above `ResolveUserID`:

```go
// ErrUserNotFound reports that no mailbox matched the address. Callers can
// distinguish it from transport failures with errors.Is.
var ErrUserNotFound = errors.New("user not found")
```

Then change the not-found return inside `ResolveUserID` from:

```go
	if len(vals) == 0 {
		return "", fmt.Errorf("user not found: %s", email)
	}
```

to:

```go
	if len(vals) == 0 {
		return "", fmt.Errorf("%w: %s", ErrUserNotFound, email)
	}
```

The message text is unchanged, so nothing that logs the error sees a difference.

- [ ] **Step 4: Update `example/main.go` to exercise the new API**

Replace the `msg := ...` and `SendMail` lines (currently lines 39-42) with:

```go
	msg := graphmail.NewMessage(
		[]string{to},
		"hello from graphmail",
		`<p>plain text body with an <img src="cid:hello.txt"> inline part</p>`,
		true,
		graphmail.WithInternetMessageID(fmt.Sprintf("<%d@example.com>", os.Getpid())),
		graphmail.WithAttachments(graphmail.Attachment{
			Name:        "hello.txt",
			ContentType: "text/plain",
			Content:     []byte("hello world"),
		}),
	)
	if err := client.SendViaDraft(ctx, userID, msg); err != nil {
		log.Fatalf("send mail: %v", err)
	}
```

- [ ] **Step 5: Verify it builds and vets cleanly**

Run: `go build ./... && go vet ./... && go test ./...`
Expected: no output from build/vet; tests PASS.

- [ ] **Step 6: Commit**

```bash
git add drafts.go client.go users.go example/main.go
git commit -m "Add draft send, Ping, and a typed not-found error"
```

---

### Task 5: Publish the library

The directory is not a git repository. It contains `example/.env`, which holds live credentials and must never be committed.

**Files:**
- Create: `.gitignore`
- Modify: `README.md`

**Interfaces:**
- Produces: the module `github.com/CoreAdvisory/core-go-graphmail` at tag `v0.1.0` on GitHub, which Task 6 depends on.

- [ ] **Step 1: Initialise the repository and exclude secrets**

Create `.gitignore`:

```gitignore
.env
example/.env
*.exe
```

Then:

```bash
git init
git symbolic-ref HEAD refs/heads/master
```

- [ ] **Step 2: Verify the secret file is ignored — do not skip this**

Run:

```bash
git status --porcelain | grep -c '\.env' ; git check-ignore -v example/.env
```

Expected: the count is `0`, and `check-ignore` prints the matching `.gitignore` rule. If `.env` appears in `git status`, stop and fix `.gitignore` before continuing.

- [ ] **Step 3: Document the new capabilities in `README.md`**

Add `Mail.ReadWrite` to the permissions table if it is not already there (it is listed for MIME import; the draft path needs it too), and add this section after the existing "Usage" code block:

````markdown
### Attachments and a caller-chosen Message-ID

`sendMail` returns no identifier and ignores `internetMessageId`. To control
the Message-ID, create a draft and send it:

```go
msg := graphmail.NewMessage(
    []string{"recipient@example.com"},
    "subject",
    `<p>see the logo: <img src="cid:logo.png"></p>`,
    true,
    graphmail.WithCC([]string{"Carol <cc@example.com>"}),
    graphmail.WithInternetMessageID("<unique@example.com>"),
    graphmail.WithAttachments(graphmail.Attachment{
        Name:        "logo.png",
        ContentType: "image/png",
        Content:     pngBytes, // raw bytes; the SDK base64-encodes them
        Inline:      true,     // ContentID defaults to Name
    }),
)

// Creates the draft, sends it, and lets Exchange file the copy in Sent Items.
err := client.SendViaDraft(ctx, userID, msg)
```

Recipient strings accept either `addr@example.com` or `Name <addr@example.com>`.

Graph caps the whole request at 4 MB and base64 adds a third, so keep total
attachment content under about 3 MB. Larger files need an upload session, which
this package does not implement.

`Ping(ctx)` acquires a token so a service can fail fast at startup rather than
on first send.
````

- [ ] **Step 4: Commit everything**

```bash
git add -A
git commit -m "Add attachments, message options, draft send, and Ping"
```

- [ ] **Step 5: Confirm before publishing, then create the public repo**

**Stop and ask the user to confirm** before this step — it creates a repository under the CoreAdvisory organisation and pushes code publicly. Once confirmed:

```bash
gh repo create CoreAdvisory/core-go-graphmail --public --source=. --remote=origin --push
git tag v0.1.0
git push origin v0.1.0
```

- [ ] **Step 6: Verify the module is fetchable**

Run:

```bash
GOFLAGS=-mod=mod go list -m github.com/CoreAdvisory/core-go-graphmail@v0.1.0
```

Expected: prints `github.com/CoreAdvisory/core-go-graphmail v0.1.0`. The proxy can lag by a few seconds; retry once if it 404s.

- [ ] **Step 7: Optional manual verification against a real tenant**

If the user has a test tenant, fill in `example/.env` (`tenantId`, `clientId`, `appSecret`, `from`, `to`) and run `go run ./example`. Expect "sent", a message in the recipient's inbox with the inline attachment, and a copy in the sender's Sent Items.

---

# Part 2 — Service

All Part 2 tasks run in `/Users/slav/go/src/github.com/slav123/emailServiceo365`, which is already a git repository containing the spec and this plan.

---

### Task 6: Module setup and helpers

**Files:**
- Create: `go.mod` (via `go mod init`)
- Create: `.gitignore`
- Create: `helpers.go`
- Create: `helpers_test.go`

**Interfaces:**
- Consumes: the published library from Task 5.
- Produces: `parseEmail(srcEmail string) (name, email string)` and `generateMessageID(email string) string`, used by Tasks 9 and 11.

- [ ] **Step 1: Initialise the module and pull dependencies**

```bash
go mod init github.com/slav123/emailServiceo365
go get github.com/CoreAdvisory/core-go-graphmail@v0.1.0
go get github.com/gin-gonic/gin
go get github.com/prometheus/client_golang/prometheus/promhttp
go get github.com/microsoftgraph/msgraph-sdk-go@v1.99.0
```

Create `.gitignore`:

```gitignore
.env
server
*.exe
```

- [ ] **Step 2: Write the failing test**

Create `helpers_test.go` — the first two functions are carried over unchanged from `emailService`, the third covers the new quote handling:

```go
package main

import (
	"strings"
	"testing"
)

func TestParseEmail(t *testing.T) {
	name, email := parseEmail("John Doe <john.doe@example.com>")

	if name != "John Doe" {
		t.Errorf("Expected name to be 'John Doe', got '%s'", name)
	}

	if email != "john.doe@example.com" {
		t.Errorf("Expected email to be 'john.doe@example.com', got '%s'", email)
	}

	_, email = parseEmail("john.doe@example.com")

	if email != "john.doe@example.com" {
		t.Errorf("Expected email to be 'john.doe@example.com', got '%s'", email)
	}
}

func TestGenerateMessageID(t *testing.T) {
	email := "test@example.com"
	messageID := generateMessageID(email)

	if !strings.Contains(messageID, "@") {
		t.Errorf("Expected message ID to contain '@', got '%s'", messageID)
	}

	if !strings.Contains(messageID, "example.com") {
		t.Errorf("Expected message ID to contain 'example.com', got '%s'", messageID)
	}

	email = "test"
	messageID = generateMessageID(email)

	if !strings.Contains(messageID, "@localhost") {
		t.Errorf("Expected message ID to contain '@localhost', got '%s'", messageID)
	}
}

func TestParseEmailStripsQuotesAndSpace(t *testing.T) {
	name, email := parseEmail(`  "Someone Else" <else@example.com>  `)

	if name != "Someone Else" {
		t.Errorf("Expected name to be 'Someone Else', got '%s'", name)
	}
	if email != "else@example.com" {
		t.Errorf("Expected email to be 'else@example.com', got '%s'", email)
	}
}

func TestGenerateMessageIDIsUnique(t *testing.T) {
	if generateMessageID("a@example.com") == generateMessageID("a@example.com") {
		t.Error("Expected two calls to produce different message IDs")
	}
}
```

- [ ] **Step 3: Run the test to verify it fails**

Run: `go test ./...`
Expected: FAIL — `undefined: parseEmail`.

- [ ] **Step 4: Create `helpers.go`**

```go
package main

import (
	"crypto/rand"
	"fmt"
	"strings"
)

// parseEmail splits "Name <addr@example.com>" into its display name and
// address. A bare address yields an empty name. Surrounding double quotes are
// stripped from the name because Graph carries it as a separate field.
func parseEmail(srcEmail string) (name string, email string) {
	s := strings.TrimSpace(srcEmail)
	open := strings.LastIndex(s, "<")
	closing := strings.LastIndex(s, ">")
	if open == -1 || closing == -1 || closing < open {
		return "", s
	}
	name = strings.Trim(strings.TrimSpace(s[:open]), `"`)
	return name, strings.TrimSpace(s[open+1 : closing])
}

// generateMessageID creates a random, globally unique RFC 2822 Message-ID,
// using the domain of the supplied address.
func generateMessageID(email string) string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand does not fail on any supported platform.
		panic(fmt.Sprintf("generate message id: %v", err))
	}

	if strings.Contains(email, "@") {
		domain := strings.Split(email, "@")[1]
		return fmt.Sprintf("<%x@%s>", b, domain)
	}
	return fmt.Sprintf("<%x@localhost>", b)
}
```

- [ ] **Step 5: Run the tests to verify they pass**

Run: `go test ./... && go vet ./...`
Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add go.mod go.sum .gitignore helpers.go helpers_test.go
git commit -m "Add module setup and address helpers"
```

---

### Task 7: Configuration

**Files:**
- Create: `config.go`
- Create: `config_test.go`

**Interfaces:**
- Consumes: nothing.
- Produces:
  - `type Config struct` with fields `TenantID, ClientID, ClientSecret, Port, APIKey string`, `AllowedNets []netip.Prefix`, `TrustedProxies []string`, `UserCacheTTL time.Duration`, `MaxAttachmentBytes int`
  - `func loadConfig() (*Config, error)`
  - `func parseIPList(s string) ([]netip.Prefix, error)`
  - `func (c *Config) ipAllowed(clientIP string) bool`

  Used by Tasks 9, 10 and 12.

- [ ] **Step 1: Write the failing test**

Create `config_test.go`:

```go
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
```

- [ ] **Step 2: Run the test to verify it fails**

Run: `go test ./... -run 'TestParseIPList|TestIPAllowed|TestLoadConfig' -v`
Expected: FAIL — `undefined: parseIPList`.

- [ ] **Step 3: Create `config.go`**

```go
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
```

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test ./... && go vet ./...`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add config.go config_test.go
git commit -m "Add environment configuration"
```

---

### Task 8: Wire types, validation and attachment decoding

**Files:**
- Create: `emails.go`
- Create: `emails_test.go`

**Interfaces:**
- Consumes: `graphmail.Attachment` (Task 2).
- Produces:
  - `type Attachment struct` and `type EmailBody struct` with the JSON tags below
  - sentinel errors `ErrNoSender`, `ErrNoRecipients`, `ErrBadAttachment`, `ErrTooLarge`
  - `func (b EmailBody) validate() error`
  - `func (b EmailBody) decodeAttachments(maxBytes int) ([]graphmail.Attachment, error)`

  Used by Tasks 9 and 11.

- [ ] **Step 1: Write the failing test**

Create `emails_test.go`:

```go
package main

import (
	"errors"
	"testing"
)

func TestValidate(t *testing.T) {
	cases := []struct {
		name string
		body EmailBody
		want error
	}{
		{
			name: "ok with only to",
			body: EmailBody{From: "a@example.com", To: []string{"b@example.com"}},
		},
		{
			name: "ok with only bcc",
			body: EmailBody{From: "a@example.com", BCC: []string{"b@example.com"}},
		},
		{
			name: "missing from",
			body: EmailBody{To: []string{"b@example.com"}},
			want: ErrNoSender,
		},
		{
			name: "from with no address",
			body: EmailBody{From: "   ", To: []string{"b@example.com"}},
			want: ErrNoSender,
		},
		{
			// emailService returned 200 here because the BCC-to-self recipient
			// was enough for SMTP. Graph has nothing to send to.
			name: "no recipients at all",
			body: EmailBody{From: "a@example.com", To: []string{}},
			want: ErrNoRecipients,
		},
		{
			name: "recipients present but blank",
			body: EmailBody{From: "a@example.com", To: []string{"", "  "}},
			want: ErrNoRecipients,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := c.body.validate()
			if c.want == nil {
				if err != nil {
					t.Fatalf("validate() = %v, want nil", err)
				}
				return
			}
			if !errors.Is(err, c.want) {
				t.Fatalf("validate() = %v, want %v", err, c.want)
			}
		})
	}
}

func TestDecodeAttachments(t *testing.T) {
	body := EmailBody{Attachments: []Attachment{
		{FileName: "a.txt", Content: "SGVsbG8gd29ybGQ=", ContentType: "text/plain", Inline: false},
		{FileName: "b.png", Content: "SGVsbG8gd29ybGQ=", ContentType: "image/png", Inline: true},
	}}

	out, err := body.decodeAttachments(1024)
	if err != nil {
		t.Fatalf("decodeAttachments: %v", err)
	}
	if len(out) != 2 {
		t.Fatalf("got %d attachments, want 2", len(out))
	}
	if string(out[0].Content) != "Hello world" {
		t.Errorf("content = %q, want decoded bytes", out[0].Content)
	}
	if out[0].Name != "a.txt" || out[0].ContentType != "text/plain" || out[0].Inline {
		t.Errorf("unexpected first attachment: %+v", out[0])
	}
	if !out[1].Inline {
		t.Error("second attachment should be inline")
	}
}

func TestDecodeAttachmentsRejectsBadBase64(t *testing.T) {
	body := EmailBody{Attachments: []Attachment{{FileName: "a.txt", Content: "!!!not base64!!!"}}}

	if _, err := body.decodeAttachments(1024); !errors.Is(err, ErrBadAttachment) {
		t.Errorf("decodeAttachments() = %v, want ErrBadAttachment", err)
	}
}

func TestDecodeAttachmentsEnforcesTotalSize(t *testing.T) {
	// Two attachments of 11 decoded bytes each, against a 15-byte limit.
	body := EmailBody{Attachments: []Attachment{
		{FileName: "a.txt", Content: "SGVsbG8gd29ybGQ="},
		{FileName: "b.txt", Content: "SGVsbG8gd29ybGQ="},
	}}

	if _, err := body.decodeAttachments(15); !errors.Is(err, ErrTooLarge) {
		t.Errorf("decodeAttachments() = %v, want ErrTooLarge", err)
	}
	if _, err := body.decodeAttachments(22); err != nil {
		t.Errorf("decodeAttachments() = %v, want nil at exactly the limit", err)
	}
}

func TestDecodeAttachmentsNone(t *testing.T) {
	out, err := EmailBody{}.decodeAttachments(1024)
	if err != nil {
		t.Fatalf("decodeAttachments: %v", err)
	}
	if len(out) != 0 {
		t.Errorf("got %d attachments, want 0", len(out))
	}
}
```

- [ ] **Step 2: Run the test to verify it fails**

Run: `go test ./... -run 'TestValidate|TestDecodeAttachments' -v`
Expected: FAIL — `undefined: EmailBody`.

- [ ] **Step 3: Create `emails.go`**

```go
package main

import (
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	graphmail "github.com/CoreAdvisory/core-go-graphmail"
)

// Attachment is a file supplied by the caller. Content is base64.
type Attachment struct {
	FileName    string `json:"fileName"`
	Content     string `json:"content"`
	ContentType string `json:"contentType"`
	Inline      bool   `json:"inline"`
}

// EmailBody is the POST /send request. The shape matches emailService exactly,
// so callers switch by changing the URL.
type EmailBody struct {
	MessageId   string       `json:"messageId,omitempty"`
	From        string       `json:"from"`
	To          []string     `json:"to"`
	CC          []string     `json:"cc,omitempty"`
	BCC         []string     `json:"bcc,omitempty"`
	Subject     string       `json:"subject"`
	Body        string       `json:"body"`
	Attachments []Attachment `json:"attachments,omitempty"`
}

var (
	ErrNoSender      = errors.New("from is required")
	ErrNoRecipients  = errors.New("at least one recipient is required")
	ErrBadAttachment = errors.New("attachment content is not valid base64")
	ErrTooLarge      = errors.New("attachments exceed the size limit")
)

// validate checks the request before any Graph call is made.
func (b EmailBody) validate() error {
	if _, addr := parseEmail(b.From); addr == "" {
		return ErrNoSender
	}
	if countAddresses(b.To)+countAddresses(b.CC)+countAddresses(b.BCC) == 0 {
		return ErrNoRecipients
	}
	return nil
}

// decodeAttachments converts the base64 payloads into library attachments,
// rejecting the request if the decoded total exceeds maxBytes. Graph caps the
// whole request at 4 MB, and base64 inflates the body by a third.
func (b EmailBody) decodeAttachments(maxBytes int) ([]graphmail.Attachment, error) {
	if len(b.Attachments) == 0 {
		return nil, nil
	}

	out := make([]graphmail.Attachment, 0, len(b.Attachments))
	total := 0
	for _, a := range b.Attachments {
		content, err := base64.StdEncoding.DecodeString(a.Content)
		if err != nil {
			return nil, fmt.Errorf("%w: %s", ErrBadAttachment, a.FileName)
		}
		total += len(content)
		if total > maxBytes {
			return nil, fmt.Errorf("%w of %d bytes", ErrTooLarge, maxBytes)
		}
		out = append(out, graphmail.Attachment{
			Name:        a.FileName,
			ContentType: a.ContentType,
			Content:     content,
			Inline:      a.Inline,
			// ContentID is left empty: the library defaults it to Name for
			// inline parts, matching the cid: values go-simple-mail produced.
		})
	}
	return out, nil
}

func countAddresses(entries []string) int {
	n := 0
	for _, e := range entries {
		if strings.TrimSpace(e) != "" {
			n++
		}
	}
	return n
}
```

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test ./... && go vet ./...`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add emails.go emails_test.go
git commit -m "Add request types, validation, and attachment decoding"
```

---

### Task 9: The Graph sender

**Files:**
- Create: `graph.go`
- Create: `graph_test.go`

**Interfaces:**
- Consumes: `Config` (Task 7), `EmailBody`/`decodeAttachments` (Task 8), `parseEmail`/`generateMessageID` (Task 6), and the library's `NewMessage`, `With*`, `ResolveUserID`, `SendViaDraft`, `ErrUserNotFound`.
- Produces:
  - `type userResolver interface { ResolveUserID(ctx context.Context, email string) (string, error) }`
  - `type draftSender interface { SendViaDraft(ctx context.Context, userID string, msg models.Messageable) error }`
  - `func newGraphSender(resolver userResolver, sender draftSender, cfg *Config) *graphSender`
  - `func (g *graphSender) Send(ctx context.Context, body EmailBody) (string, error)`
  - `func (g *graphSender) Check(ctx context.Context, email string) error`
  - `func buildMessage(body EmailBody, messageID string, atts []graphmail.Attachment) models.Messageable`

  `*graphmail.Client` satisfies both interfaces, which is how Task 12 wires it.

- [ ] **Step 1: Write the failing test**

Create `graph_test.go`:

```go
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
```

- [ ] **Step 2: Run the test to verify it fails**

Run: `go test ./... -run 'TestBuildMessage|TestSend|TestUserID|TestCheck' -v`
Expected: FAIL — `undefined: newGraphSender`.

- [ ] **Step 3: Create `graph.go`**

```go
package main

import (
	"context"
	"fmt"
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

// Check reports whether the address resolves to a mailbox this app can see.
func (g *graphSender) Check(ctx context.Context, email string) error {
	_, err := g.userID(ctx, email)
	return err
}

// userID resolves an address to a Graph user ID, caching successes for
// UserCacheTTL. Failures are not cached, so a transient Graph error does not
// stick.
func (g *graphSender) userID(ctx context.Context, email string) (string, error) {
	g.mu.RLock()
	entry, ok := g.cache[email]
	g.mu.RUnlock()
	if ok && g.now().Before(entry.expires) {
		return entry.id, nil
	}

	id, err := g.resolver.ResolveUserID(ctx, email)
	if err != nil {
		return "", err
	}

	g.mu.Lock()
	g.cache[email] = cacheEntry{id: id, expires: g.now().Add(g.cfg.UserCacheTTL)}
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
```

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test ./... && go vet ./...`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add graph.go graph_test.go
git commit -m "Add the Graph send path with a user-ID cache"
```

---

### Task 10: Access-control middleware

**Files:**
- Create: `middleware.go`
- Create: `middleware_test.go`

**Interfaces:**
- Consumes: `Config` (Task 7).
- Produces: `func accessControl(cfg *Config) gin.HandlerFunc`, used by Task 12.

- [ ] **Step 1: Write the failing test**

Create `middleware_test.go`:

```go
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
```

- [ ] **Step 2: Run the test to verify it fails**

Run: `go test ./... -run TestAccessControl -v`
Expected: FAIL — `undefined: accessControl`.

- [ ] **Step 3: Create `middleware.go`**

```go
package main

import (
	"crypto/subtle"
	"log/slog"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

// accessControl gates the service. An API key, when configured, is the only
// thing checked. Otherwise the caller's IP must match ALLOWED_SENDERS. With
// neither set the service is open, matching emailService.
//
// In IP mode the verdict depends on TRUSTED_PROXIES, since that decides
// whether ClientIP believes X-Forwarded-For.
func accessControl(cfg *Config) gin.HandlerFunc {
	return func(c *gin.Context) {
		switch {
		case cfg.APIKey != "":
			if !validKey(c, cfg.APIKey) {
				slog.Warn("rejected request with bad API key", "path", c.Request.URL.Path, "ip", c.ClientIP())
				c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
				return
			}
		case len(cfg.AllowedNets) > 0:
			if !cfg.ipAllowed(c.ClientIP()) {
				slog.Warn("rejected request from disallowed IP", "path", c.Request.URL.Path, "ip", c.ClientIP())
				c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "forbidden"})
				return
			}
		}
		c.Next()
	}
}

// validKey accepts the key as either X-API-Key or an Authorization bearer
// token, compared in constant time.
func validKey(c *gin.Context, want string) bool {
	got := c.GetHeader("X-API-Key")
	if got == "" {
		got = strings.TrimPrefix(c.GetHeader("Authorization"), "Bearer ")
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}
```

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test ./... && go vet ./...`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add middleware.go middleware_test.go
git commit -m "Add API key and IP allowlist access control"
```

---

### Task 11: Handlers

**Files:**
- Create: `handlers.go`
- Create: `handlers_test.go`

**Interfaces:**
- Consumes: `EmailBody` and the sentinel errors (Task 8), `graphmail.ErrUserNotFound` (Task 4).
- Produces:
  - `type sender interface { Send(ctx context.Context, body EmailBody) (string, error); Check(ctx context.Context, email string) error }` — satisfied by `*graphSender`
  - `func sendEmailHandler(s sender) gin.HandlerFunc`
  - `func checkEmailHandler(s sender) gin.HandlerFunc`
  - `func healthHandler() gin.HandlerFunc`
  - `func statusForError(err error) int`

  Used by Task 12.

- [ ] **Step 1: Write the failing test**

Create `handlers_test.go`:

```go
package main

import (
	"context"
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
}

func (s *stubSender) Send(ctx context.Context, body EmailBody) (string, error) {
	s.gotBody = body
	return s.messageID, s.sendErr
}

func (s *stubSender) Check(ctx context.Context, email string) error {
	return s.checkErr
}

func newHandlerRouter(s sender) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/send", sendEmailHandler(s))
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
```

- [ ] **Step 2: Run the test to verify it fails**

Run: `go test ./... -run 'TestSendHandler|TestCheckHandler|TestHealthHandler' -v`
Expected: FAIL — `undefined: sendEmailHandler`.

- [ ] **Step 3: Create `handlers.go`**

```go
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	graphmail "github.com/CoreAdvisory/core-go-graphmail"
	"github.com/gin-gonic/gin"
)

// sender is the send path as the HTTP layer sees it, so handlers can be tested
// without a tenant. *graphSender implements it.
type sender interface {
	Send(ctx context.Context, body EmailBody) (string, error)
	Check(ctx context.Context, email string) error
}

// sendEmailHandler sends an email as the mailbox named in "from".
func sendEmailHandler(s sender) gin.HandlerFunc {
	return func(c *gin.Context) {
		var body EmailBody
		if err := c.BindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}

		messageID, err := s.Send(c.Request.Context(), body)
		if err != nil {
			slog.Error("send failed", "from", body.From, "err", err)
			c.JSON(statusForError(err), gin.H{"error": err.Error()})
			return
		}

		c.JSON(http.StatusOK, gin.H{"status": 1, "messageId": messageID})
	}
}

// checkEmailHandler reports whether the address resolves to a mailbox this app
// can see. It replaces emailService's SMTP credential check.
func checkEmailHandler(s sender) gin.HandlerFunc {
	return func(c *gin.Context) {
		email := c.Param("email")
		if email == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "email is required"})
			return
		}

		if err := s.Check(c.Request.Context(), email); err != nil {
			c.JSON(statusForError(err), gin.H{"error": err.Error()})
			return
		}

		c.JSON(http.StatusOK, gin.H{"status": 1, "message": "Email settings are correct"})
	}
}

// healthHandler is pure liveness. Credentials are proven once at startup with
// Ping, so this makes no Graph call.
func healthHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": 1, "message": "got health"})
	}
}

// statusForError maps the send path's errors onto HTTP status codes.
func statusForError(err error) int {
	switch {
	case errors.Is(err, ErrNoSender), errors.Is(err, ErrNoRecipients), errors.Is(err, ErrBadAttachment):
		return http.StatusBadRequest
	case errors.Is(err, ErrTooLarge):
		return http.StatusRequestEntityTooLarge
	case errors.Is(err, graphmail.ErrUserNotFound):
		return http.StatusNotFound
	default:
		return http.StatusInternalServerError
	}
}
```

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test ./... && go vet ./...`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add handlers.go handlers_test.go
git commit -m "Add HTTP handlers"
```

---

### Task 12: Wire up main

**Files:**
- Create: `main.go`

**Interfaces:**
- Consumes: everything from Tasks 6-11 plus the library's `NewClient` and `Ping`.
- Produces: the runnable binary.

- [ ] **Step 1: Create `main.go`**

```go
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"

	graphmail "github.com/CoreAdvisory/core-go-graphmail"
	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

var (
	Version string
	Build   string
)

func main() {
	fmt.Printf("Build: %s, Version: %s\n", Build, Version)

	if err := run(); err != nil {
		slog.Error("startup failed", "err", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}

	client, err := graphmail.NewClient(cfg.TenantID, cfg.ClientID, cfg.ClientSecret)
	if err != nil {
		return fmt.Errorf("build graph client: %w", err)
	}

	// Fail fast on bad credentials rather than on the first send.
	if err := client.Ping(context.Background()); err != nil {
		return fmt.Errorf("verify graph credentials: %w", err)
	}

	svc := newGraphSender(client, client, cfg)

	router := gin.Default()
	router.ForwardedByClientIP = true
	if err := router.SetTrustedProxies(cfg.TrustedProxies); err != nil {
		return fmt.Errorf("set trusted proxies: %w", err)
	}

	router.Use(accessControl(cfg))

	router.POST("/send", sendEmailHandler(svc))
	router.GET("/check/:email", checkEmailHandler(svc))
	router.GET("/health", healthHandler())
	router.GET("/health/", healthHandler())
	router.GET("/metrics", gin.WrapH(promhttp.Handler()))

	slog.Info("starting server",
		"port", cfg.Port,
		"tenant", cfg.TenantID,
		"authMode", authMode(cfg),
	)

	return router.Run(":" + cfg.Port)
}

// authMode describes the active gate for the startup log, without leaking the
// key itself.
func authMode(cfg *Config) string {
	switch {
	case cfg.APIKey != "":
		return "api-key"
	case len(cfg.AllowedNets) > 0:
		return fmt.Sprintf("ip-allowlist(%d)", len(cfg.AllowedNets))
	default:
		return "open"
	}
}
```

- [ ] **Step 2: Verify it builds and the whole suite passes**

Run: `go build ./... && go vet ./... && go test ./...`
Expected: no build or vet output; tests PASS.

- [ ] **Step 3: Verify startup validation works**

Run: `TENANT_ID= CLIENT_ID= CLIENT_SECRET= go run .`
Expected: exits non-zero with `TENANT_ID is required` (the map iterates in random order, so any one of the three names is acceptable).

Then run with junk credentials:

```bash
TENANT_ID=00000000-0000-0000-0000-000000000000 CLIENT_ID=x CLIENT_SECRET=y go run .
```

Expected: exits non-zero with `verify graph credentials: ...` — proving `Ping` runs before the port opens.

- [ ] **Step 4: Commit**

```bash
git add main.go
git commit -m "Wire up the server"
```

- [ ] **Step 5: Manual end-to-end check against a real tenant**

This needs a real app registration with `Mail.Send`, `Mail.ReadWrite` and `User.Read.All` granted and admin-consented. Ask the user for credentials, or skip and note it as unverified.

```bash
TENANT_ID=... CLIENT_ID=... CLIENT_SECRET=... go run . &

curl http://localhost:8090/health/
curl http://localhost:8090/check/you@yourtenant.com

curl -X POST http://localhost:8090/send \
-d '{
  "from": "you@yourtenant.com",
  "to": ["Someone <someone@example.com>"],
  "subject": "Test Email",
  "body": "<b>This is a test email.</b>",
  "attachments": [
    {"fileName": "inline.txt", "content": "SGVsbG8gd29ybGQ=", "contentType": "text/plain", "inline": true},
    {"fileName": "attachment.txt", "content": "SGVsbG8gd29ybGQ=", "contentType": "text/plain", "inline": false}
  ]
}'
```

Expected: `{"status":1,"messageId":"<...@yourtenant.com>"}`, the mail arrives, a copy is in the sender's Sent Items, and the recipient's `Message-ID` header equals the returned value.

---

### Task 13: Packaging and documentation

**Files:**
- Create: `Dockerfile`, `Makefile`, `.github/workflows/docker.yaml`, `README.md`, `CLAUDE.md`

**Interfaces:**
- Consumes: the working service from Task 12.
- Produces: no code interfaces.

- [ ] **Step 1: Create the `Dockerfile`**

```dockerfile
FROM golang:1.25-alpine AS golang

WORKDIR /app
COPY . .

RUN go mod download
RUN go mod verify

RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags="-s -w -X main.Version=`date -u +%Y%m%d.%H%M`" -o /server .

FROM gcr.io/distroless/static-debian11

COPY --from=golang /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=golang /server .

EXPOSE 8090

CMD ["/server"]
```

- [ ] **Step 2: Create the `Makefile`**

```makefile
build:
	podman build --platform linux/amd64 -t emailserviceo365 .

test:
	go test ./...
	go vet ./...

deployau:
	aws ecr get-login-password --region ap-southeast-2 --profile core | podman login --username AWS --password-stdin 668418223955.dkr.ecr.ap-southeast-2.amazonaws.com
	podman tag emailserviceo365:latest 668418223955.dkr.ecr.ap-southeast-2.amazonaws.com/emailserviceo365:latest
	podman push 668418223955.dkr.ecr.ap-southeast-2.amazonaws.com/emailserviceo365:latest

deploypl:
	aws ecr get-login-password --region eu-central-1 | podman login --username AWS --password-stdin 024062626448.dkr.ecr.eu-central-1.amazonaws.com
	podman tag emailserviceo365:latest 024062626448.dkr.ecr.eu-central-1.amazonaws.com/emailserviceo365:latest
	podman push 024062626448.dkr.ecr.eu-central-1.amazonaws.com/emailserviceo365:latest
```

- [ ] **Step 3: Create `.github/workflows/docker.yaml`**

```yaml
name: build and push

on:
  push:
    branches: [master]

permissions:
  id-token: write
  contents: read

jobs:
  test:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-go@v5
        with:
          go-version: '1.25'
      - run: go test ./...
      - run: go vet ./...

  build:
    needs: test
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - uses: aws-actions/configure-aws-credentials@v4
        with:
          aws-region: eu-central-1
          role-to-assume: ${{ secrets.AWS_ROLE_ARN }}
      - uses: aws-actions/amazon-ecr-login@v2
        id: ecr
      - name: Build and push
        env:
          REGISTRY: ${{ steps.ecr.outputs.registry }}
        run: |
          docker build -t $REGISTRY/emailserviceo365:latest -t $REGISTRY/emailserviceo365:${{ github.sha }} .
          docker push $REGISTRY/emailserviceo365:latest
          docker push $REGISTRY/emailserviceo365:${{ github.sha }}
```

Ask the user to confirm the AWS account and role secret before relying on this workflow; it is modelled on `emailService`'s but that one used static keys.

- [ ] **Step 4: Write `README.md`**

Cover, with the wording adapted from the spec: what the service does; the Azure app registration permissions (`Mail.Send`, `Mail.ReadWrite`, `User.Read.All`, Application, admin-consented); the environment variable table from the spec including the `TRUSTED_PROXIES` warning for IP mode; every endpoint with a runnable `curl` and its real response; the error table; and a "Differences from emailService" section listing the five behaviour changes from the spec (`from` display name ignored, 200 now means filed, empty `to` is a 400, two Graph round-trips, attachment cap).

State plainly that `POST /set`, `GET /set/:email` and `GET /mailboxes/:email` do not exist, because credentials are no longer per-account.

- [ ] **Step 5: Write `CLAUDE.md`**

Follow the structure of `emailService`'s: project overview, build and test commands, environment variables, architecture (the file table from this plan), how the send path works, API endpoints, and known rough edges. Include specifically:

- The send path is create-draft-then-send, which is what makes the returned `Message-ID` real; `sendMail` would not.
- `ALLOWED_SENDERS` holds caller **IP addresses and CIDRs**, not sender email addresses, and only applies when `API_KEY` is unset.
- Its verdict depends on `TRUSTED_PROXIES`, so both must be set together behind a load balancer.
- Attachments are capped at `MAX_ATTACHMENT_BYTES` because Graph limits the request to 4 MB; larger files would need an upload session, which neither the service nor the library implements.

- [ ] **Step 6: Verify the image builds**

Run: `make build`
Expected: the image builds. If podman is unavailable, `docker build -t emailserviceo365 .` is an acceptable substitute.

- [ ] **Step 7: Commit**

```bash
git add Dockerfile Makefile .github README.md CLAUDE.md
git commit -m "Add packaging and documentation"
```

---

## Verification checklist

Run at the end, in `/Users/slav/go/src/github.com/slav123/emailServiceo365`:

- [ ] `go test ./...` passes
- [ ] `go vet ./...` is silent
- [ ] `make build` produces an image
- [ ] `git -C ../../CoreAdvisory/core-go-graphmail status --porcelain` shows no `.env`
- [ ] The manual send in Task 12 Step 5 produced a message whose `Message-ID` header matches the API response, with a copy in Sent Items
