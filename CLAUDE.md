# CLAUDE.md

Guidance for Claude Code (or any agent) working in this repository.

## Project overview

`emailServiceo365` is a Go REST service that sends email as Microsoft 365 users via Microsoft Graph
application permissions, instead of SMTP + IMAP. It is a drop-in replacement for `emailService`'s send
API — `POST /send` accepts the same JSON request and returns the same JSON response shape — but it is
stateless: it holds no per-account credentials, and every send goes through one Azure AD app
registration acting as whichever mailbox `from` resolves to.

It wraps `github.com/CoreAdvisory/core-go-graphmail`, an external library that owns Graph auth, user
lookup, attachment building, and the create-draft-then-send call. This repository is the HTTP layer,
configuration, and access control on top of it — it contains no Graph SDK calls of its own outside
`graph.go`'s use of the library's interfaces.

## Build and test commands

```bash
go build ./...       # compile; also what CI-equivalent runs first
go test ./...         # unit tests; entirely offline, no network calls
go vet ./...           # static checks
make test             # runs go test ./... && go vet ./...
make build             # podman build --platform linux/amd64 -t emailserviceo365 .
```

`go build ./...` from the module root produces a binary literally named `emailServiceo365` (it matches
the module/directory name) — it is gitignored; do not commit it.

Running locally requires real or dummy Azure credentials, since `run()` calls `client.Ping` before the
router is even constructed and exits non-zero if it fails:

```bash
TENANT_ID=... CLIENT_ID=... CLIENT_SECRET=... go run .
```

## Environment variables

| Variable | Default | Notes |
| --- | --- | --- |
| `TENANT_ID` | required | Azure AD tenant |
| `CLIENT_ID` | required | App registration |
| `CLIENT_SECRET` | required | App registration secret |
| `PORT` | `8090` | HTTP listen port |
| `API_KEY` | unset | Gates `/send` and `/check/:email` when set; takes precedence over `ALLOWED_SENDERS` |
| `ALLOWED_SENDERS` | unset | **Caller IP addresses/CIDRs**, not email addresses — see below. Only consulted when `API_KEY` is unset |
| `USER_CACHE_TTL` | `1h` | Address→Graph-user-ID cache lifetime |
| `MAX_ATTACHMENT_BYTES` | `3145728` | Total decoded attachment bytes allowed per send |
| `TRUSTED_PROXIES` | `127.0.0.1,10.0.0.0/8` | Hops trusted for `X-Forwarded-For`; feeds `router.SetTrustedProxies` |

`loadConfig` (`config.go`) validates all of this once at startup and returns an error that makes the
process exit rather than fail on first request. `parseIPList` parses `ALLOWED_SENDERS` with
`net/netip`; a malformed entry aborts startup.

### `ALLOWED_SENDERS` is IP addresses, not sender emails

The name is inherited from `emailService` and is actively misleading here: it holds caller **IP
addresses and CIDR blocks** (`config.go`'s `parseIPList`/`ipAllowed`), gating who may call the API —
not which mailbox a caller may send as. It only applies when `API_KEY` is unset (`middleware.go`,
`accessControl`); if `API_KEY` is set, `ALLOWED_SENDERS` is never consulted.

### `TRUSTED_PROXIES` is load-bearing whenever `ALLOWED_SENDERS` is used

`accessControl`'s IP check reads `c.ClientIP()`, and Gin only honours `X-Forwarded-For` from hops
listed in `TRUSTED_PROXIES` (`router.SetTrustedProxies`, set in `main.go`'s `newRouter`). Too broad a
proxy list lets a caller forge `X-Forwarded-For` and spoof an allowed address; too narrow a list makes
every request appear to come from the load balancer. The two variables must be set together, matching
the real deployment topology, whenever IP-mode access control is in play.

## Architecture

Single `main` package at the repo root.

| File | Responsibility |
| --- | --- |
| `main.go` | Config load, Graph client + timeout-bounded `Ping`, `newRouter` (route registration, trusted proxies, access-control wiring), `run`, `serve` (HTTP server timeouts + graceful shutdown) |
| `config.go` | `Config` struct, env parsing, defaults, `ALLOWED_SENDERS`/`TRUSTED_PROXIES` parsing, validation |
| `graph.go` | `graphSender`: address→user-ID cache, `EmailBody` → library calls (`ResolveUserID`, `SendViaDraft`) |
| `emails.go` | `EmailBody`/`Attachment` wire types, request validation, attachment decode/size-check, sentinel errors |
| `handlers.go` | HTTP handlers (`sendEmailHandler`, `checkEmailHandler`, `healthHandler`), error→status mapping |
| `middleware.go` | `accessControl`: API key, else caller-IP allowlist |
| `helpers.go` | `parseEmail` (display-name/address split), `validAddress` (OData-filter safety), `generateMessageID` |

Handlers depend on a `sender` interface (`Send`, `Check`), implemented by `*graphSender`, so the HTTP
layer is testable with a stub and no live tenant. `graphSender` itself depends on two narrow
interfaces, `userResolver` and `draftSender`, both satisfied by `*graphmail.Client` — this is what lets
`graph_test.go` exercise the send path without a network call.

## Address validation is a security control, not tidiness

`validAddress` (`helpers.go`) rejects any address containing `'`, `"`, or `\`, and requires
`net/mail.ParseAddress` to round-trip the string unchanged — so the display-name form fails it. It
guards exactly one thing: the library's `ResolveUserID` builds `filter := fmt.Sprintf("mail eq '%s'",
email)` with **no escaping**. `core-go-graphmail` is a published dependency pinned at v0.1.0 and is not
ours to patch, so the escaping has to happen on this side of the call.

Two concrete failures it prevents: `o'brien@example.com` is a legitimate address that produces a
malformed filter and a permanent, confusing `500`; and `GET /check/a' or startswith(mail,'ceo` (Gin
unescapes `%27` into a quote) produces a *valid* filter that returns `200` if any mailbox in the tenant
starts with `ceo` — a directory-enumeration oracle, unauthenticated in the default open mode.

It applies to exactly two inputs: the parsed `from` address (`EmailBody.validate`, → `ErrNoSender`) and
the `/check/:email` path parameter (`checkEmailHandler`, → `ErrInvalidAddress`, mapped to 400 in
`statusForError`). **Do not extend it to `to`/`cc`/`bcc`** — those never reach the filter, they only
become Graph recipient objects, and callers rely on the `Name <addr@example.com>` form there.

## How the send path works

`graphSender.Send` (`graph.go`), called from `sendEmailHandler`:

0. `sendEmailHandler` wraps the body in `http.MaxBytesReader` at `2 × MaxAttachmentBytes` *before*
   binding — twice the decoded budget covers base64 inflation plus the JSON envelope. The bind is
   `ShouldBindJSON`, deliberately **not** `BindJSON`: `BindJSON` is `MustBindWith`, which aborts with
   its own 400 and commits the header, which would then fight the 413 Gin derives from
   `http.MaxBytesError`. Don't switch it back.
1. `body.validate()` — rejects a `from` that is empty or fails `validAddress` (see above), or zero
   recipients across `to`+`cc`+`bcc`.
2. `body.decodeAttachments(cfg.MaxAttachmentBytes)` — for each attachment, first checks the running
   total against `maxDecodedLen(a.Content)`, an upper bound computed *without* decoding, so an
   oversized payload is never materialised in memory; then decodes and re-checks the exact total. Both
   checks are load-bearing: the bound is the DoS guard, the post-decode total is the precise limit.
3. `parseEmail(body.From)` extracts the bare address; the display name is discarded here (Exchange
   sets `From` from the mailbox, not from caller input).
4. `g.userID(ctx, fromAddr)` — checked against an in-memory `map[string]cacheEntry` guarded by an
   `RWMutex`; a hit that hasn't expired (`USER_CACHE_TTL`) skips the Graph call. **The key is
   lowercased**, because Graph's `mail eq` is case-insensitive: `a@x.com` and `A@X.com` resolve to the
   same mailbox, and keying on the raw caller string would let one mailbox mint unlimited entries in a
   cache that never evicts. Only successful resolutions are cached — a transient Graph error never
   sticks. Expired entries are not proactively evicted; they are just overwritten the next time that
   same address is looked up (see "Known rough edges").
5. `generateMessageID(fromAddr)` builds a fresh, random `<hex@domain>` Message-ID from the sender's
   domain.
6. `buildMessage` calls `graphmail.NewMessage` with `WithCC`, `WithBCC`, `WithInternetMessageID`, and
   `WithAttachments`. The body is always sent as HTML.
7. `g.sender.SendViaDraft(ctx, userID, msg)` — this is two Graph calls under the hood (create the
   draft, then send it), which is **the only way to get a real, caller-visible `Message-ID`** back:
   Graph's plain `sendMail` action returns no identifier and ignores a caller-supplied
   `internetMessageId`. Because the send goes through a draft, Exchange also files the sent copy in
   Sent Items as part of the same operation — the response only comes back once both steps succeed.
8. Handler returns `200 {"status":1,"messageId":"<...>"}`.

`graphSender.Check` runs the same `parseEmail` + lowercase normalisation and then calls `userID`,
discarding the ID — so `/check` and `/send` share one cache entry per mailbox rather than one per
spelling.

## Process lifecycle

`run` (`main.go`) does three things worth knowing before changing them:

- **`client.Ping` is wrapped in a 15-second `context.WithTimeout`**, with a log line on each side. An
  AAD token endpoint that hangs rather than refusing would otherwise leave the process never listening
  and never logging anything — the operator sees silence and App Runner rolls the deploy back with no
  diagnostic.
- **`serve` builds an explicit `http.Server`** (10s read-header, 60s read, 120s write, 120s idle)
  instead of `router.Run`, which sets only `Addr` and `Handler`. Without timeouts idle connections are
  never reaped and a hung Graph call is unbounded — a regression against the old service, which
  bounded SMTP at 10s connect / 20s send. `WriteTimeout` is the largest because a single send is two
  Graph round-trips plus Kiota's internal retries.
- **`SIGTERM`/`SIGINT` triggers `srv.Shutdown` with a 30-second budget.** App Runner sends `SIGTERM` on
  every deploy; a send killed between `CreateDraft` and `SendDraft` leaves a permanent orphaned draft
  in a real user's mailbox. `http.ErrServerClosed` is the expected result of a clean stop and must not
  be reported as a failure.

## API endpoints

| Method | Path | Gated? | Notes |
| --- | --- | --- | --- |
| `POST` | `/send` | yes | See send path above |
| `GET` | `/check/:email` | yes | Resolves the address, no send |
| `GET` | `/health` | **no** | Registered before `accessControl`; no Graph call |
| `GET` | `/health/` | **no** | Same handler as `/health`, kept so there's no redirect |
| `GET` | `/metrics` | **no** | `promhttp.Handler()`, stock Go runtime collectors only |

`/health`, `/health/`, and `/metrics` are registered in `newRouter` *before*
`router.Use(accessControl(cfg))` — Gin snapshots the middleware chain at registration time, so routes
registered earlier never pick up middleware registered later. This is deliberate: AWS App Runner's
health probe can't send an API key header, and 401-ing it would roll the deploy back. Don't "tidy" the
route registration into a single block above `router.Use` — `main_test.go`'s
`TestRouterLeavesProbeEndpointsUngated` will fail if the ordering regresses.

Full request/response examples and the error-status table are in `README.md`; don't duplicate them
here.

## Known rough edges

- **The user-ID cache never actively evicts.** `graphSender.cache` only grows or overwrites; there is
  no sweep for expired entries. Accepted because only successful lookups are cached and the key is
  lowercased, so the map is bounded by the number of distinct real mailboxes this deployment actually
  sends as — not by request volume. That premise is what the lowercasing protects; don't remove it.
- **A failed send can orphan a draft.** `SendViaDraft` creates a draft and then sends it. If the send
  half fails, the draft stays in the user's Drafts folder and nothing cleans it up. Under a Graph
  brownout with a retrying client these accumulate. Not fixed here — it would need a compensating
  delete in `core-go-graphmail`, which is a pinned external dependency.
- **`ALLOWED_SENDERS` is IP-based despite its name**, and its correctness depends entirely on
  `TRUSTED_PROXIES` matching the real proxy topology. Get this wrong and the allowlist is either
  bypassable or useless.
- **Attachments are capped at `MAX_ATTACHMENT_BYTES`** (default 3 MiB decoded) because Graph limits the
  whole request to 4 MB and base64 adds roughly a third. Larger files need a Graph upload session,
  which neither this service nor `core-go-graphmail` implements.
- **No CI workflow is checked in.** Deployment/CI wiring is intentionally out of scope for this repo
  right now and is being handled separately by the project owner.
