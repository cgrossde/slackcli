# WebSocket Real-Time Connection

How slackcli connects to Slack's internal WebSocket gateway with its saved xoxc token plus `d` and optional DBSC-bound `dbd` cookies. This documents the private client protocol, not RTM or Socket Mode.

## Background

The Slack web and desktop apps maintain a persistent WebSocket connection to receive messages, reactions, presence changes, and all other real-time events. This is distinct from the two public APIs:

- **RTM API** (`rtm.start` / `rtm.connect`) — deprecated, does not accept xoxc tokens.
- **Socket Mode** — requires a bot token and an installed Slack app; not usable here.

The internal gateway accepts xoxc tokens directly, identical to every other API call this tool makes. No app installation or workspace admin approval is needed.

## Gateway URL

```
wss://wss-primary.slack.com/?token=<xoxc-TOKEN>&gateway_server=<GWSERVER_ID>
```

Required query parameters:

| Parameter | Source | Notes |
|---|---|---|
| `token` | Keychain xoxc token | Same token used for all API calls |
| `gateway_server` | `client.userBoot` response | Workspace-specific gateway ID |

The `d=<xoxd>` cookie must be present on the WebSocket upgrade request. DBSC-protected sessions also require the short-lived `dbd` cookie. Missing or rejected session cookies produce an HTTP 403 handshake response.

The `wss-primary.slack.com` hostname is fixed. The gateway URL is reusable across reconnects, but every connection obtains current cookies from the automatic session provider.

## Getting the Gateway Server ID

The `gateway_server` value is returned by `client.userBoot`, which is the first API call the Slack client makes after login. This is a workspace-scoped identifier that does not change between sessions.

`client.userBoot` is a POST to `https://<workspace>.slack.com/api/client.userBoot` with the standard token form field. The response JSON contains a `self.id` and a top-level `gateway_server` field.

```json
{
  "ok": true,
  "gateway_server": "E12345ABCDE-1",
  ...
}
```

Alternatively, the value can be scraped from the active WebSocket URL in a live browser session (visible under the Network → WS tab in DevTools as the `gateway_server` query parameter).

## Dialing the Connection

`internal/slack/websocket.go` uses `gorilla/websocket` with the same uTLS Chrome fingerprint and 15-second network timeout as HTTP API requests. The upgrade request sends the current browser cookies:

```go
cookie := "d=" + credentials.Cookie
if credentials.DBDCookie != "" {
    cookie += "; dbd=" + credentials.DBDCookie
}
headers := http.Header{}
headers.Set("Cookie", cookie)
headers.Set("User-Agent", chromeUA)
headers.Set("Origin", "https://app.slack.com")

conn, response, err := dialer.DialContext(ctx, gatewayURL, headers)
```

The WebSocket handshake keeps the Chrome ClientHello but restricts ALPN to `http/1.1` (`chromeHTTP1Client`). Chrome's default ALPN also offers `h2`; CloudFront edges serving `wss-primary.slack.com` select it, and gorilla's HTTP/1.1 upgrade then fails with `malformed HTTP response "\x00\x00\x12\x04…"` (an HTTP/2 SETTINGS frame). Chrome itself offers only `http/1.1` for WebSocket connections.

The `dbd` pair is omitted when the workspace has no detected DBSC session. Callers do not read cookies directly from Keychain; `slack.SessionProvider` supplies them before every initial connection and reconnect.

If the handshake returns HTTP 403 and the session has a dbd cookie, the client asks the provider for forced DBSC renewal and retries once. A second HTTP 403 returns an error with the exact `auth reauth --workspace …` recovery command. Other handshake failures do not launch Chromium.

## Event Stream

Events arrive as JSON objects. The top-level `type` field identifies the event. These are the same type names as the slack-go `EventMapping` in `websocket_managed_conn.go`:

| Type | Meaning |
|---|---|
| `hello` | Connection established. Contains `num_connections`. |
| `message` | New message, edit, or deletion in any channel the user is a member of. |
| `reaction_added` / `reaction_removed` | Emoji reaction on a message. |
| `channel_marked` | Read cursor moved (another session read messages). |
| `im_marked` | Read cursor moved for a DM. |
| `presence_change` | User came online or went away. |
| `member_joined_channel` / `member_left_channel` | Channel membership change. |
| `user_typing` | Another user is composing a message. |
| `channel_created` / `channel_deleted` / `channel_rename` | Channel lifecycle. |
| `team_join` | New workspace member. |
| `user_change` / `user_profile_changed` | Profile update. |
| `desktop_notification` | Push notification payload (fires for unread mentions). |

Thread replies arrive as `message` events with `thread_ts` set. The `subtype` field is `message_replied` on the root message update; individual replies have no subtype.

**Mention extraction.** The `Event` struct carries a `Mentions []string` field populated by `ReadEvent`. It contains all bare user IDs found in `<@UXXXX>` patterns in the event text. This is used by `slackcli live --mention` to filter events that mention the authenticated user without requiring a text scan in the caller.

**Channel field for reaction events.** The Slack gateway does not set a top-level `channel` field on `reaction_added` / `reaction_removed` events. Instead, the channel is nested in `item.channel`. `ReadEvent` transparently promotes `item.channel` to the top-level `Event.Channel` field so all callers (filtering, display) treat reaction events identically to message events.

**Attachment field.** Message events may carry an `Attachments []Attachment` field on the `Event` struct, populated by `ReadEvent` from the `attachments` array in the wire JSON. Attachments represent link unfurls and forwarded DM previews — each carries `AuthorName`, `AuthorLink`, `Title`, `TitleLink`, `Pretext`, `Text`, `FromURL`, `ServiceName`, `ImageURL`, `ThumbURL`, and `Footer`. Callers should check `len(Event.Attachments) > 0` to detect forwarded content; this is the only way to recover the original message body when a user forwards a DM to a channel (the top-level `text` field contains only the user's annotation, not the forwarded content).

Full event reference: the `EventMapping` var in `github.com/slack-go/slack@v0.23.1/websocket_managed_conn.go` lists every handled type with its corresponding Go struct.

## Reconnection

The connection requires periodic ping/pong to stay alive. The Slack client sends a JSON ping frame on a fixed interval and expects a pong response:

```json
{"type":"ping","id":1}
```

Response:

```json
{"type":"pong","reply_to":1}
```

If the connection closes, `slackcli live` reconnects up to three times with 1 s, 3 s, and 9 s backoff. Each reconnect checks the saved dbd expiry and obtains current cookies. It does not interrupt a healthy connection solely because the saved cookie expires.

## Implementation Notes

- The gateway server ID is fetched once at startup and reused for reconnects.
- `internal/session` renews a known dbd at or below two minutes remaining. A WebSocket HTTP 403 forces one renewal and retry.
- Interactive authentication and automatic renewal share the persistent-profile lock, so they cannot write Chromium profile state concurrently.
- The token remains in the WebSocket URL query string because Slack's gateway protocol requires it.
- One WebSocket connection receives events for all channels the user belongs to.
- The `flannel=3`, `batch_presence_aware=1`, `no_query_on_subscribe=1`, and `lazy_channels=1` query parameters are sent by the official client but are not required for basic functionality.
