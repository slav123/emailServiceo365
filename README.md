# emailServiceo365

A small Go REST service that sends email as Microsoft 365 users via Microsoft Graph application
permissions, instead of SMTP + IMAP. It is a drop-in replacement for
[`emailService`](https://github.com/slav123/emailService)'s send API: `POST /send` accepts the same
JSON request and returns the same JSON response shape, so callers switch by changing a URL.

It wraps [`github.com/CoreAdvisory/core-go-graphmail`](https://github.com/CoreAdvisory/core-go-graphmail),
which handles Graph auth, user lookup, attachment building, and the create-draft-then-send call that
gives the response a real `Message-ID`.

The service is stateless. It holds no per-account credentials — every send goes through the same
Azure AD app registration, using Graph application permissions to act as whichever mailbox the `from`
address resolves to.

## Azure app registration

Grant and admin-consent these **Application** permissions on the app registration used for
`CLIENT_ID` / `CLIENT_SECRET`:

| Permission | Why |
| --- | --- |
| `Mail.Send` | Send email as the resolved user |
| `Mail.ReadWrite` | Create the draft that `SendViaDraft` sends |
| `User.Read.All` | Resolve an email address to a Graph user ID |

All three must be **Application** permissions (not Delegated) with admin consent granted in the
tenant, since there is no signed-in user — the service authenticates as itself via client credentials.

## Configuration

Everything is read from the environment at startup. Config is validated once; the process exits
immediately if a required variable is missing or a value fails to parse, rather than failing on the
first request.

| Variable | Default | Purpose |
| --- | --- | --- |
| `TENANT_ID` | — (required) | Azure AD tenant ID |
| `CLIENT_ID` | — (required) | App registration client ID |
| `CLIENT_SECRET` | — (required) | App registration client secret |
| `PORT` | `8090` | HTTP listen port |
| `API_KEY` | unset | If set, required on every `/send` and `/check/:email` request. Takes precedence over `ALLOWED_SENDERS`. |
| `ALLOWED_SENDERS` | unset | **Caller IP addresses and CIDR blocks**, comma-separated (e.g. `203.0.113.7,10.0.0.0/8`) — see the warning below. Only consulted when `API_KEY` is unset. |
| `USER_CACHE_TTL` | `1h` | How long a successful address→Graph-user-ID lookup is cached |
| `MAX_ATTACHMENT_BYTES` | `3145728` (3 MiB) | Total decoded attachment bytes allowed per message |
| `TRUSTED_PROXIES` | `127.0.0.1,10.0.0.0/8` | Hops trusted to set `X-Forwarded-For`; feeds Gin's `SetTrustedProxies` |

### `ALLOWED_SENDERS` does not hold email addresses

Despite the name inherited from `emailService`, `ALLOWED_SENDERS` in this service is a list of
**caller IP addresses and CIDR blocks**, not sender email addresses. It gates *who may call the API*,
not *which mailbox they may send as* — any caller that passes the gate can send as any mailbox in the
tenant. It only takes effect when `API_KEY` is unset; if `API_KEY` is set, `ALLOWED_SENDERS` is ignored
entirely. With both unset, the service is open, matching `emailService`'s default.

### `TRUSTED_PROXIES` must be set correctly whenever `ALLOWED_SENDERS` is used

The IP allowlist checks `c.ClientIP()`, which only trusts `X-Forwarded-For` from hops listed in
`TRUSTED_PROXIES`. This coupling matters:

- **Too broad** a `TRUSTED_PROXIES` list (or the wrong hops) lets a caller forge `X-Forwarded-For` and
  spoof an allowed IP, bypassing the allowlist entirely.
- **Too narrow** a list means every request appears to originate from the load balancer's address, so
  either everyone is rejected or — worse — everyone matches an overly broad allowlist entry.

Behind a load balancer or reverse proxy, `ALLOWED_SENDERS` and `TRUSTED_PROXIES` must be configured
together, pointing at the real front-end. Deploying with the default `TRUSTED_PROXIES` behind an
unexpected proxy topology silently defeats the IP allowlist.

## Endpoints

`POST /send` and `GET /check/:email` are gated by the access control described above. `GET /health`,
`GET /health/`, and `GET /metrics` are registered **before** the access-control middleware and are
always reachable without credentials — see [Unauthenticated health and metrics](#unauthenticated-health-and-metrics) below.

### `POST /send`

Request and response are byte-for-byte what `emailService` accepted and returned.

```bash
curl -X POST http://localhost:8090/send \
  -H "Content-Type: application/json" \
  -H "X-API-Key: $API_KEY" \
  -d '{
    "from": "Sender Name <sender@example.com>",
    "to": ["recipient@example.com"],
    "cc": [],
    "bcc": [],
    "subject": "Test email",
    "body": "<p>Hello from emailServiceo365</p>",
    "attachments": [
      {
        "fileName": "note.txt",
        "content": "SGVsbG8sIHdvcmxkIQ==",
        "contentType": "text/plain",
        "inline": false
      }
    ]
  }'
```

Response (`200`):

```json
{"status":1,"messageId":"<3f9a2b1c4d5e6f708192a3b4c5d6e7f8@example.com>"}
```

`X-API-Key` can also be sent as `Authorization: Bearer <key>`. `to`, `cc`, and `bcc` entries accept
either a bare address (`a@example.com`) or a display-name form (`Someone <a@example.com>`); at least
one recipient across all three fields is required. `attachments` is optional; each entry's `content` is
base64.

### `GET /check/:email`

Confirms the address resolves to a mailbox this app registration can see, replacing `emailService`'s
SMTP credential check.

```bash
curl http://localhost:8090/check/someone@example.com -H "X-API-Key: $API_KEY"
```

Response (`200`):

```json
{"status":1,"message":"Email settings are correct"}
```

Unknown mailbox (`404`):

```json
{"error":"user not found: someone@example.com"}
```

### `GET /health` and `GET /health/`

Pure liveness — makes no Graph call. Credentials are verified once at startup instead
(`client.Ping`). Both paths are registered so there is no redirect between them.

```bash
curl http://localhost:8090/health
```

```json
{"status":1,"message":"got health"}
```

### `GET /metrics`

Prometheus scrape endpoint (`promhttp.Handler()`, the stock Go runtime collectors — process, GC,
goroutine counts, and so on; no custom application metrics are registered).

```bash
curl http://localhost:8090/metrics
```

### Unauthenticated health and metrics

`/health`, `/health/`, and `/metrics` are registered on the router **before**
`router.Use(accessControl(cfg))`, so they never pass through the API-key or IP-allowlist check,
regardless of how `API_KEY` or `ALLOWED_SENDERS` are configured. This is deliberate: AWS App Runner's
health probe cannot send a custom header, and 401-ing it would roll back every deploy. The practical
consequence is that `/metrics` is reachable by anyone who can reach the service at all, and it exposes
stock Go runtime information (not tenant data, mailbox contents, or credentials). `/send` and
`/check/:email` remain fully gated.

## Errors

Every error response is `{"error":"<message>"}`.

| Condition | Status |
| --- | --- |
| Malformed JSON body | `400` |
| `from` missing, unparseable, or not a plain mailbox address | `400` |
| `/check/:email` address is not a plain mailbox address | `400` |
| No `to`, `cc`, or `bcc` recipients | `400` |
| Attachment `content` is not valid base64 | `400` |
| Missing or wrong `API_KEY` | `401` |
| Caller IP not in `ALLOWED_SENDERS` | `403` |
| Mailbox not found in the tenant | `404` |
| Decoded attachments exceed `MAX_ATTACHMENT_BYTES` | `413` |
| Request body exceeds twice `MAX_ATTACHMENT_BYTES` | `413` |
| Graph draft-create or draft-send failure | `500` |

### Address validation

The `from` address (after the display name is stripped) and the `/check/:email` path parameter must
each be a bare, parseable mailbox address — `a@example.com`, not `Bob <a@example.com>` and not
anything containing a quote or backslash. This is not cosmetic: that one address is interpolated into
Graph's OData user filter (`mail eq '<addr>'`) without escaping, so a quote would let a caller rewrite
the query. Both rejections are `400`.

Addresses in `to`, `cc`, and `bcc` are **not** subject to this — they never reach the filter, only
Graph recipient objects — so the `Name <addr@example.com>` form keeps working there.

The `413` message names the attachment that pushed the request over the limit, e.g.:

```json
{"error":"attachments exceed the size limit: big.pdf pushes total over 3145728 bytes"}
```

Graph throttling (`429`) and transient backend errors (`503`/`504`) are already retried with
`Retry-After` by the underlying Kiota HTTP middleware; the service adds no retry logic of its own.

## Differences from `emailService`

Worth knowing before pointing a caller at this service instead of the old one:

1. **The `from` display name is ignored.** Exchange stamps the outgoing `From` header from the
   mailbox itself. The display name in `from` is still parsed out, but it only feeds the address
   lookup — it never reaches the recipient. (Display names on `to`, `cc`, and `bcc` *are* honoured.)
2. **A `200` now means the message was accepted *and* filed in Sent Items.** The old service answered
   as soon as SMTP accepted the message, then moved a BCC'd copy into Sent Items via a delayed IMAP
   `MOVE` — a caller had no way to know whether filing actually worked. Here, the draft-create and
   draft-send Graph calls both complete before the response is sent, so a `200` guarantees a copy
   exists in Sent Items.
3. **Zero recipients across `to`, `cc` *and* `bcc` is now a `400`.** It used to return `200`, because
   the BCC-to-self address was itself enough of a recipient for SMTP to accept the message. Now at
   least one real recipient is required — but the count is taken across all three fields together, so
   an empty `to` with a non-empty `cc` or `bcc` is still a perfectly good request and returns `200`.
   Only a request with no addresses anywhere is rejected.
4. **Sends cost two Graph round-trips, not one SMTP conversation.** Creating the draft and then
   sending it is what makes the returned `Message-ID` genuine and caller-visible (Graph's `sendMail`
   action returns no identifier and ignores a caller-supplied one). This makes `POST /send` slower
   than the old single SMTP exchange.
5. **Attachments are capped** at `MAX_ATTACHMENT_BYTES` (default 3 MiB, decoded). Graph limits the
   whole request to 4 MB and base64 encoding inflates the payload by roughly a third, so the cap sits
   comfortably under that. Files larger than the cap are rejected outright; supporting them would
   require a Graph upload session, which neither this service nor `core-go-graphmail` implements. The
   whole request body is separately capped at twice `MAX_ATTACHMENT_BYTES`, so an oversized body is
   refused with `413` before it is read into memory.
6. **The sender is no longer BCC'd on their own message.** The old service added the sending account
   as a BCC recipient — that was how a copy reached Sent Items, via a delayed IMAP `MOVE`. Here the
   draft-then-send flow files the Sent Items copy itself, so the sender is no longer on the envelope
   and **no copy arrives in their INBOX**. Anything downstream that relied on that inbox copy —
   a filter, a rule, an archiver — needs rethinking.
7. **The `Message-ID` domain now comes from `from`.** It used to be built from the domain of the
   stored SMTP `userName` for the account. Now it is the domain of the `from` address on the request.
   For most accounts these were the same string; where they differed, the generated `Message-ID`
   changes domain.
8. **Per-send timeouts come from the HTTP server, not an SMTP client.** The old service bounded work
   with go-simple-mail's 10s connect and 20s send timeouts. There is no SMTP client here, so the
   bounds are the `http.Server` timeouts in `main.go` (60s read, 120s write, 120s idle) plus whatever
   the caller's own client enforces. A slow Graph call is bounded by the write timeout, which is sized
   for two Graph round-trips plus Kiota's internal retries.

### Endpoints that no longer exist

`POST /set`, `GET /set/:email`, and `GET /mailboxes/:email` **do not exist** in this service. They
existed in `emailService` to store and inspect per-account SMTP/IMAP credentials; this service has no
datastore and holds no per-account credentials at all, since every mailbox is reached through the same
Graph application permissions.

## Known limitations

- **The address→Graph-user-ID cache never evicts expired entries.** Lookups are cached by email
  address for `USER_CACHE_TTL`, but an expired entry is only replaced (not removed) the next time that
  same address is looked up — there is no background sweep. In practice this is bounded: only
  successful lookups are cached, the key is lowercased so case variants of one address share an entry,
  and cache growth is therefore capped by the number of distinct real mailboxes the service actually
  sends as, not by the volume of traffic. Accepted as-is for this deployment.
- **A failed send can leave an orphaned draft.** A send is two Graph calls: create the draft, then send
  it. If the second fails after the first succeeded, the draft stays in the sender's Drafts folder and
  nothing cleans it up — the caller gets a `500`, retries, and creates another. Under a Graph brownout,
  with the underlying Kiota client retrying on top, these accumulate in real users' mailboxes and have
  to be cleared by hand.
- **Attachments over `MAX_ATTACHMENT_BYTES` are rejected, not chunked.** See "Differences from
  `emailService`" above.
- **Single tenant per deployment.** One set of `TENANT_ID`/`CLIENT_ID`/`CLIENT_SECRET` serves the whole
  process.
- **No send log.** Nothing is persisted; a restart loses no state because none is kept, but there is
  also no history to query.

## Build and run

```bash
go build ./...
go test ./...
go vet ./...
```

Run locally:

```bash
TENANT_ID=... CLIENT_ID=... CLIENT_SECRET=... go run .
```

### Docker / Podman image

```bash
make build
```

which runs:

```bash
podman build --platform linux/amd64 -t emailserviceo365 .
```

`docker build -t emailserviceo365 .` is an equivalent substitute if podman is unavailable. The image
is a multi-stage build: `golang:1.25-alpine` compiles a static binary (`Version` and `Build` both
stamped via `-ldflags`; `make build` passes the short git SHA as the `BUILD` build-arg, defaulting to
`unknown`), copied into `gcr.io/distroless/static-debian11` alongside the CA certificate bundle Graph
TLS needs. `GIN_MODE=release` is set in the image so Gin does not log route registrations and ANSI
colour codes into CloudWatch. The container listens on `8090` and runs `/server` as its entrypoint.

### Startup and shutdown

At startup the process loads config, then verifies the Azure credentials with `client.Ping` under a
15-second timeout, logging on both sides of the call — a hanging AAD token endpoint shows up in the
logs instead of as a silent process that never opens a port. Any failure exits non-zero before the
listener starts.

On `SIGTERM` or `SIGINT` — App Runner sends `SIGTERM` on every deploy — the server stops accepting
connections and drains in-flight requests for up to 30 seconds before exiting. This matters because a
send killed between the draft-create and draft-send Graph calls leaves an orphaned draft in a real
user's mailbox.

`make deployau` and `make deploypl` tag and push the built image to this project's ECR repositories in
`ap-southeast-2` and `eu-central-1` respectively; both expect `aws` credentials/profile and a running
`podman` to already be configured.
