# emailServiceo365 — design

A drop-in replacement for [`emailService`](https://github.com/slav123/emailService)'s send API, backed by
Microsoft Graph application permissions instead of SMTP + IMAP. It wraps
`github.com/CoreAdvisory/core-go-graphmail`, extending that library with the pieces it is missing.

Date: 2026-08-12

## Goals

- `POST /send` accepts the same JSON and returns the same JSON as `emailService`, so callers switch by
  changing a URL.
- Sent mail appears in the sender's Sent Items, without the BCC-to-self + delayed IMAP `MOVE` trick.
- No datastore. The service holds no per-account credentials, so `POST /set`, `GET /set/:email` and
  `GET /mailboxes/:email` disappear.
- Attachment support (including inline `cid:` parts) lands in `core-go-graphmail`, not in the service.

## Non-goals

- Attachments larger than the Graph request limit (upload sessions).
- More than one Microsoft 365 tenant per deployment.
- Persisting a log of sent messages (`addLog`/`updateLogStatus` were already dead code upstream).
- Retry policy beyond what the Graph SDK middleware already does.
- Reading mail, folder management, or anything else the old service did not do.

## Part 1 — extending `core-go-graphmail`

The library covers auth (`NewClient`), user lookup (`ResolveUserID`) and a plain `SendMail`. It cannot
attach files, and `sendMail` returns nothing, so a caller cannot learn or choose the message's
`Message-ID`. Four additions close that gap. All are source-compatible: existing callers such as
`core-go-migrate` keep compiling untouched.

### `attachments.go`

A transport-neutral attachment type, so callers never import `msgraph-sdk-go/models`:

```go
type Attachment struct {
    Name        string
    ContentType string
    Content     []byte // raw bytes; the package base64-encodes
    Inline      bool
    ContentID   string // cid: target; defaults to Name when Inline
}
```

It builds `models.NewFileAttachment()` parts, setting `name`, `contentType`, `contentBytes`, `isInline`
and `contentId`. The constructor already stamps `@odata.type: #microsoft.graph.fileAttachment`, which
Graph rejects the request without.

`ContentID` defaulting to `Name` reproduces what `go-simple-mail` put on the wire, so HTML bodies that
reference `cid:logo.png` keep resolving after the cutover.

### Message options

Rather than a third positional constructor, `NewMessage` gains variadic options:

```go
func NewMessage(to []string, subject, body string, isHTML bool, opts ...MessageOption) models.Messageable

WithCC(cc []string)          WithBCC(bcc []string)
WithAttachments(a ...Attachment)
WithInternetMessageID(id string)
WithFrom(addr, name string)
```

`NewMessageWithCC` stays, reimplemented over the options.

### `drafts.go`

Graph's `sendMail` action returns no identifier and will not honour a caller-supplied
`internetMessageId`. Creating a draft and then sending it does both:

```go
func (c *Client) CreateDraft(ctx context.Context, userID string, msg models.Messageable) (string, error)
func (c *Client) SendDraft(ctx context.Context, userID, msgID string) error
func (c *Client) SendViaDraft(ctx context.Context, userID string, msg models.Messageable) error
```

`CreateDraft` posts to `/users/{id}/messages`; `SendDraft` posts to `/users/{id}/messages/{id}/send`,
after which Exchange moves the message to Sent Items itself. This costs two Graph calls per send instead
of one — the price of a real, caller-chosen `Message-ID`.

### Recipient display names

The existing `recipients` helper sets `emailAddress.address` to whatever string it is given, so
`"Someone <a@b.com>"` would reach Graph as a single malformed address. It is extended to split the
`Name <addr>` form and set `emailAddress.name` and `emailAddress.address` separately, leaving bare
addresses untouched. This fixes a latent bug for every caller rather than working around it in the
service.

### `Ping`

`NewClient` performs no network I/O — a bad secret surfaces on first send. `Ping(ctx) error` acquires a
token through the existing unexported `token` helper so a caller can fail fast at startup.

### Library housekeeping

- The package has no tests today. The additions get pure builder tests: option composition, inline vs
  attached, `ContentID` defaulting, base64 round-trip, `@odata.type` presence. No network.
- README: attachment example, and `Mail.ReadWrite` added to the permissions table for the draft path.
- The directory is not a git repository. It is published to `github.com/CoreAdvisory/core-go-graphmail`
  as a **public** repo and tagged, so `emailServiceo365` depends on it normally — no `replace`, no
  vendoring, no build-time credentials.

## Part 2 — the service

### Configuration

Environment only, validated at startup; the process exits if a required variable is missing or `Ping`
fails.

| Variable | Default | Purpose |
| --- | --- | --- |
| `TENANT_ID` | — (required) | Azure AD tenant |
| `CLIENT_ID` | — (required) | App registration |
| `CLIENT_SECRET` | — (required) | App secret |
| `PORT` | `8090` | HTTP listen port |
| `API_KEY` | unset | If set, required on every request |
| `ALLOWED_SENDERS` | unset | Caller IP/CIDR allowlist, used only when `API_KEY` is unset |
| `USER_CACHE_TTL` | `1h` | Address → Graph user ID cache lifetime |
| `MAX_ATTACHMENT_BYTES` | `3145728` | Total decoded attachment bytes per message |
| `TRUSTED_PROXIES` | `127.0.0.1,10.0.0.0/8` | Gin trusted proxy list |

### Access control

Any caller that reaches this service can send as any mailbox in the tenant, so it is gated by one of two
mechanisms, chosen by configuration:

1. **`API_KEY` set** — every request must carry it as `X-API-Key` or `Authorization: Bearer <key>`,
   compared with `subtle.ConstantTimeCompare`. `ALLOWED_SENDERS` is ignored; the key alone decides.
2. **`API_KEY` unset, `ALLOWED_SENDERS` set** — the caller's IP must match the list. Entries are bare
   addresses (`203.0.113.7`) or CIDR blocks (`10.0.0.0/8`), IPv4 or IPv6, comma-separated. They are
   parsed once at startup with `net/netip`; a malformed entry aborts startup rather than silently
   failing open.
3. **Both unset** — open, exactly like `emailService`, so it drops in unchanged.

The client IP comes from `c.ClientIP()`, which trusts `X-Forwarded-For` only from the hops listed in
`TRUSTED_PROXIES`. That coupling is the sharp edge of the IP mode: too broad a proxy list lets a caller
spoof its way past the allowlist with a forged header, while too narrow a list sees the load balancer's
address instead of the real client and rejects everyone. Deployments using this mode must set
`TRUSTED_PROXIES` to the actual front-end, and the README says so.

The Azure app registration needs `Mail.Send`, `Mail.ReadWrite` (drafts) and `User.Read.All`, all as
**Application** permissions with admin consent.

### Files

Single `main` package at the repo root, mirroring `emailService`'s layout.

| File | Responsibility |
| --- | --- |
| `main.go` | config load, Graph client + `Ping`, Gin router, routes |
| `config.go` | `Config` struct, env parsing, defaults, validation |
| `graph.go` | `graphSender`: user-ID cache, `EmailBody` → library calls |
| `emails.go` | `EmailBody` / `Attachment` wire types, sentinel errors |
| `handlers.go` | HTTP handlers, using the request context |
| `middleware.go` | access control: API key, else caller-IP allowlist |
| `helpers.go` | `parseEmail`, `generateMessageID` (carried over verbatim) |

Handlers depend on an interface, not on Graph:

```go
type sender interface {
    Send(ctx context.Context, body EmailBody) (messageID string, err error)
    Check(ctx context.Context, email string) error
}
```

so every handler path is testable with a stub and no tenant.

### `POST /send`

Request and response are byte-for-byte what `emailService` accepted and returned:

```json
{"from":"Sender <you@example.com>","to":["a@example.com"],"cc":[],"bcc":[],
 "subject":"...","body":"<b>html</b>",
 "attachments":[{"fileName":"a.txt","content":"<base64>","contentType":"text/plain","inline":false}]}
```
```json
{"status":1,"messageId":"<hex@example.com>"}
```

Flow:

1. Bind JSON; `parseEmail(from)` yields the address.
2. Reject an empty `from`, or a message with no `to`, `cc` or `bcc` recipients.
3. Sum decoded attachment sizes; reject over `MAX_ATTACHMENT_BYTES`.
4. Resolve the address to a Graph user ID, memoised in an RWMutex-guarded map with `USER_CACHE_TTL`.
   Only successful lookups are cached.
5. `generateMessageID(fromAddr)` → `<hex@domain>`, where the domain comes from `from`. The old service
   took it from the stored `userName`.
6. Build the message via `graphmail.NewMessage(...)` with `WithCC`, `WithBCC`,
   `WithInternetMessageID` and `WithAttachments`. Body is always `text/html`, as before.
7. `SendViaDraft`.
8. `200 {"status":1,"messageId":"<...>"}`.

#### Recipient addresses

Every `to`, `cc` and `bcc` entry accepts either a bare address (`a@example.com`) or a display-name form
(`Someone Else <a@example.com>`, including a quoted name), exactly as `emailService` did. Each entry runs
through `parseEmail`, and the two halves are set separately on the Graph recipient — `emailAddress.name`
and `emailAddress.address` — rather than being handed over as one string, which Graph would treat as a
malformed address. `parseEmail` gains a trim of surrounding double quotes so `"Someone Else" <a@b.com>`
yields the name `Someone Else`; the old code left the quotes in place because SMTP wanted them there.

Unlike `from`, recipient display names **are** honoured: Graph puts them in the outgoing headers, so this
is the one place the `Name <addr>` form still affects what the recipient sees. An entry with an empty
address is dropped, matching the library's existing `recipients` helper.

### `GET /check/:email`

Resolves the address against Graph, confirming the mailbox exists and the app can see it. Same shape as
the old SMTP credential check: `{"status":1,"message":"Email settings are correct"}`, or `404` with the
Graph error.

### `GET /health/` and `GET /metrics`

`/health/` is pure liveness: `{"status":1,"message":"got health"}`. It makes no Graph call — credentials
are proven once at startup instead. Both `/health` and `/health/` are registered, so the old `301` goes
away. `/metrics` serves the Prometheus default collectors, as before.

### Errors

Every error stays `{"error":"<message>"}`. Sentinel errors in the service map to status codes via
`errors.Is`.

| Condition | Status |
| --- | --- |
| Malformed JSON, empty `from`, no recipients, bad base64 | 400 |
| Missing or wrong `API_KEY` | 401 |
| Caller IP not in `ALLOWED_SENDERS` | 403 |
| Mailbox not found in the tenant | 404 |
| Attachments over the byte limit | 413 |
| Graph create/send failure | 500 |

Graph throttling (429) and transient backend errors (503/504) are already retried with `Retry-After` by
the Kiota HTTP middleware, so the service adds no retry logic.

## Behaviour differences from `emailService`

Worth knowing before cutover:

- **The display name in `from` is ignored.** Exchange stamps the `From` header from the mailbox itself.
  The name is still parsed, but only feeds the lookup.
- **A 200 now means the message was accepted *and* filed.** The old service answered as soon as SMTP
  accepted, then moved the copy blind five seconds later; a caller could not tell whether filing
  worked. Here, both steps complete before the response.
- **`"to": []` is a 400.** It used to return 200, because the BCC-to-self recipient was enough for SMTP.
- **Sends are slower.** Two Graph round-trips replace one SMTP conversation.
- **Attachments are capped** at `MAX_ATTACHMENT_BYTES` (default 3 MB). Graph limits the request to 4 MB
  and base64 adds a third. Bigger files need an upload session, which is out of scope.

## Testing

Test-driven, and entirely offline:

- **Library**: attachment building, option composition, `ContentID` defaulting, base64 round-trip, and
  recipient parsing — bare address, `Name <addr>`, `"Quoted Name" <addr>`, empty entry dropped.
- **`helpers_test.go`**: carried over from `emailService`, extended for the quote-trimming change.
- **Config**: env parsing, defaults, missing-required detection, and IP-list parsing — bare IPv4/IPv6,
  CIDR, whitespace tolerance, malformed entry rejected at startup.
- **Message building**: `EmailBody` → `models.Messageable`, asserting recipient names and addresses,
  HTML body, `internetMessageId`, inline vs attached parts.
- **Handlers**: every status code in the table above, driven through `httptest` against a stub `sender`.
- **Middleware**: the full precedence matrix — key set (present, absent, wrong, and that a set key makes
  the IP list irrelevant), key unset with an IP list (inside a CIDR, outside it, IPv6), and both unset
  meaning open.

Live Graph sends stay manual: a documented `curl` sequence in the README plus the library's `example/`.

## Deployment

Unchanged in shape from `emailService`: multi-stage Docker build (`golang:1.25-alpine` → distroless
static) with `Version`/`Build` injected via ldflags, a Makefile that builds with podman and pushes to ECR
in `ap-southeast-2` and `eu-central-1`, and a GitHub Actions workflow on `master`. Because the library is
public, no build-time credentials are needed. `MONGO_URI` is replaced by the Azure variables; the App
Runner port must match `PORT` (8090) — the old Terraform had this wrong and is not carried over.

## Implementation phases

1. Extend `core-go-graphmail` (attachments, options, drafts, `Ping`) with tests; init the repo, publish
   it public, tag it.
2. Service scaffolding: module, config, helpers, and their tests.
3. Send path: message building and `graphSender`.
4. HTTP layer: handlers, middleware, routes.
5. Packaging: Dockerfile, Makefile, CI, README, CLAUDE.md.
