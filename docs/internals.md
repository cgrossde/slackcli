# Implementation Internals

This document covers implementation details that span multiple commands. For an overview of the project architecture, see `ARCHITECTURE.md`.

## HTTP client and TLS fingerprinting

Slack revokes sessions that do not present a browser-like TLS fingerprint. The `internal/slack/client.go` module addresses this by using `github.com/rusq/chttp/v2`, which wraps `refraction-networking/utls` to emulate Chrome's TLS ClientHello and HTTP/2 SETTINGS frames.

A `transport.FuncTransport` wrapper injects browser headers on every request: `sec-ch-ua`, `sec-fetch-dest`, `sec-fetch-mode`, `sec-fetch-site`, and `Origin`.

The `chromeUA` constant is pinned to `Chrome/143.0.7499.4`. It is intentionally a stable Chrome-compatible API fingerprint and is independent of whether login used Chrome, Edge, or another Chromium-based browser; update it only when changing the fingerprint strategy.

`NewClient` seeds a `cookiejar` with static d/dbd cookies for passive auth inspection and login validation. Normal commands use `NewSessionClient`; its transport asks `internal/session.Provider` for current cookies before each HTTP request. Session cookies are sent only to `slack.com` and its subdomains; every other host, including cross-domain redirect hops, gets no Cookie header. It refreshes and retries once when a Slack Web API call (`/api/…`) made with a dbd cookie returns HTTP 403. The WebSocket handshake applies the same policy at initial connection and reconnect.

Tests use `NewClientWithHTTP(token, cookie, httpClient)` to inject a plain `*http.Client` pointing at the test server. Methods that exercise static cookie injection use `NewClient`; automatic renewal tests inject a `SessionProvider` into `NewSessionClient` or exercise the session transport directly.

## Two-layer architecture

The codebase uses a two-layer design for command execution and output formatting.

Layer 1 consists of `cmd/`, `internal/session/`, and `internal/slack/`. These packages implement command execution, automatic DBSC renewal, and Slack protocol calls. They return `(string, error)` without truncation or annotation and do not handle output presentation.

Layer 2 is `internal/output/presenter.go`, wired into `main.go`. This layer handles overflow truncation, appends an `[exit:N | Xms]` footer, and attaches stderr when needed.

When overflow fires, the truncation notice includes three hints:
- `Explore: cat <file> | grep <pattern>` / `cat <file> | tail 100` — navigate the dump file
- `Narrow: slackcli search --channel <channel> --from <user> --after <date> --before <date> "<keywords>"` — refine the query; `(see: slackcli search --help)` links to the full flag reference

The `WrapWithPresenter` function in `main.go` captures a command's stdout into a buffer, runs the command, then passes `(stdout, stderr, exitCode, elapsed)` to `output.Format`. This decoupling allows Layer 1 to remain simple and testable.

For login and reauth, the presenter is applied inline in `makeLoginRunE` because timing must wrap the browser session.

## errAlreadyPresented sentinel

`errAlreadyPresented` is a sentinel error defined in `main.go`. It is returned by `RunE` implementations that have already written a formatted `output.Format` block and need `run()` to exit non-zero without emitting a second presenter block.

The `run()` function recognises this sentinel: it skips the presenter, returns the error so `main()` exits non-zero, and produces no additional output.

Never call `os.Exit` inside a `RunE` implementation. Doing so makes the code path untestable and violates the `run()` contract.

## Keychain storage

Workspace credentials are stored in the macOS Keychain via `internal/keychain/keychain.go`. One generic-password item is maintained per workspace: service `slackcli.bound` for signed release builds (item readable only by slackcli; other programs get a password prompt), service `slackcli` for development builds. Release builds move existing `slackcli` items to `slackcli.bound` on first use. See ARCHITECTURE.md → Authentication Flow → Who can read the items.

The value is a JSON-encoded `Entry` containing the workspace, xoxc token, `d` cookie, optional `dbd` cookie with domain/path/expiry metadata, save time, team ID, and Enterprise Grid metadata. Browser login validates the complete cookie set through `auth.test` before saving, so failed reauthentication leaves the previous entry in place. Automatic renewal requires the active entry to save successfully, then propagates domain-wide cookies to entries with the same Enterprise ID; sibling failures are logged at debug level and do not fail the active command.
Missing entries are signalled by the `ErrNotFound` sentinel. Callers use `errors.Is` to check for this condition.


### Default workspace item

A second item tracks the default workspace:
  service  = "slackcli.bound" (release) or "slackcli" (dev builds)
  account  = "__default__"
  password = workspace domain string (plain text, not JSON)

Managed by internal/keychain/default.go: SetDefault, GetDefault,
DeleteDefault (no-op when absent), ResolveDefault.

ResolveDefault order:
  1. Stored default (GetDefault)
  2. Single saved workspace (implicit)
  3. Error — ambiguous or empty
## Cobra wiring rules

Several conventions apply when using the Cobra command framework:

- Never set `RunE` on a command group. Bare group invocation must show help.
- `MarkFlagRequired` must be called on the exact command that owns the flag, not on parent groups.
- Flag errors and RunE errors are caught by `run()` after `root.Execute()` returns and formatted through `output.Format`. RunE errors additionally trigger help output before the error block (see Help and error UX below).
- A `RunE` that writes its own presenter output must return `errAlreadyPresented`.

## Help and error UX

Help layout: Usage and flags render first; the Long description appears below.
This is set via root.SetHelpTemplate in buildRoot — the template emits
UsageString first, then Long. All commands inherit this automatically.

--help bypass: WrapWithPresenter redirects cmd.OutOrStdout() to a capture
buffer. Cobra's --help handler writes to OutOrStdout(), which would swallow
help into the buffer and never flush it. WrapWithPresenter saves the default
HelpFunc before the redirect, then sets a replacement that temporarily swaps
OutOrStdout() to finalOut, calls the saved HelpFunc, then swaps back.

Error path: When a wrapped command's RunE returns a non-nil error,
WrapWithPresenter calls cmd.HelpFunc()(cmd, args) and writes a blank line to
finalOut before emitting the presenter block. The caller sees:
  [help output]

  [stderr] error message
  [exit:1 | Xms]

This means no-arg or bad-arg invocations are always self-documenting.

## Write operations and channel allowlist

The `send`, `react`, `delete`, `forward`, and `snippet` commands write to Slack. To prevent accidental writes to arbitrary channels, all write operations are gated by an allowlist embedded into the binary at build time from `internal/slack/allowlist.txt` (gitignored).

```
# internal/slack/allowlist.txt — one channel ID per line
C0123456789  # #general
C9876543210  # #team-alerts
```

`(*Client).SendMessage`, `(*Client).AddReaction`, `(*Client).RemoveReaction`, `(*Client).DeleteMessage`, `(*Client).ForwardMessage`, and `(*Client).CreateSnippet` in `internal/slack/send.go` each check the allowlist before touching the Slack API and return an error immediately if the channel is not listed. This enforcement is at the API client layer. The one exception: after verifying the send key, `cmd/sendkey.go` calls `(*Client).AllowConversation(channelID)`, which `SendMessage`, `AddReaction`, and `RemoveReaction` (and only those) also accept. See `docs/send.md` → Send key.

To permit writing to a new channel, add its ID to `internal/slack/allowlist.txt` and rebuild the binary. See `allowlist.txt.example` in the same directory for format details.


## Browser credential extraction (CDP)

`internal/browser/extractor.go` implements credential extraction via the Chrome DevTools Protocol (CDP) with no third-party browser automation library. CDP is supported by Chromium-based browsers such as Chrome, Edge, Chromium, Brave, Vivaldi, and Opera.

Flow:
1. `FindChromiumBinary()` searches for Chromium-based browsers at well-known application paths and on `PATH`. `SLACKCLI_BROWSER` overrides the search; `CHROME_APP` remains supported for compatibility.
2. `chromiumProfileDir()` returns `~/.config/slackcli/chrome-profile` (overridden by `SLACKCLI_BROWSER_PROFILE`; `SLACKCLI_CHROME_PROFILE` remains supported).
3. If CDP port 9235 is already reachable, the CLI reuses that endpoint without checking whether it belongs to the executable selected by `SLACKCLI_BROWSER`. To force the selected browser, stop the existing CDP listener before login.
4. If CDP port 9235 is not reachable, `launchChromium()` spawns the selected binary with `--remote-debugging-port=9235`. Internal callers can select unified headless mode while using the same profile.
5. `cdpFindOrOpenPage()` navigates a tab to the workspace URL.
6. `cdpExtractCredentials()` polls every 2s via `cdpConnect` (a hand-rolled RFC 6455 WebSocket client):
   - `Runtime.evaluate` reads the xoxc token from `localStorage.localConfig_v2`.
   - `Network.getCookies` reads the `d` cookie and optional DBSC-bound `dbd` cookie, including `dbd` domain, path, and expiry.
   The xoxc token and `d` cookie must be present before the function returns; `dbd` remains optional for sessions that do not use DBSC.
7. The tab is closed. A Chromium process launched by slackcli receives CDP `Browser.close`, and slackcli waits for process exit so profile state is flushed. Force-kill is used only if CDP is unavailable or the graceful-close timeout expires.

## Automatic DBSC renewal

`internal/session/session.go` is the production client factory and implements `slack.SessionProvider`.

1. A known dbd expiry at or below two minutes triggers proactive renewal. Missing dbd or missing expiry metadata does not: the workspace may not use DBSC, so the request runs normally. If proactive renewal fails while the saved dbd has not yet expired, the saved cookies are used and a later 403 renews reactively.
2. An HTTP 403 from a Slack Web API path (`/api/…`), sent with a dbd cookie, triggers forced renewal and one retry. A 403 from a file host such as `files.slack.com` is an ordinary permission denial and is returned unchanged. Sessions without dbd, other status codes, Slack JSON errors, transport timeouts, and non-Slack hosts never trigger browser activity.
3. `Refresh` receives the cookies the rejected request used. When the provider or Keychain already holds different, usable cookies, another request renewed them in the meantime and they are reused without launching Chromium again.
4. Renewal uses `internal/browser.RenewDBD`, which launches unified headless Chromium with the persistent profile and waits for dbd's value or expiry to change. Chrome refreshes a DBSC session only when a request lacks the bound cookie, so a profile dbd still equal to the saved one is deleted via `Network.deleteCookies` before the workspace reload; a profile dbd that already differs (renewed elsewhere) is returned without a reload. It does not read xoxc from localStorage.
5. A 30-second advisory lock serializes renewal across processes. The 60-second renewal budget starts only after that lock is held. Browser extraction and renewal also share a profile lock, so interactive authentication cannot write the profile concurrently. Interactive login closes a headless Chromium left on the CDP port by an interrupted renewal instead of attaching to it.
6. Renewed cookies are checked with `auth.test` before anything is saved; a rejected renewal leaves the active and sibling entries unchanged. The active Keychain entry is then saved before retrying. The refreshed d/dbd pair propagates to entries with the same Enterprise ID; `grid_workspaces` is the fallback when Enterprise ID is absent.

`internal/slack/session_transport.go` buffers only request bodies that do not already expose `GetBody`, preserving write retries without copying ordinary replayable bodies. Each network attempt retains the existing 15-second timeout; browser renewal has its own bounded context. A second HTTP 403 is returned with the exact `auth reauth --workspace …` recovery command, as is a Web API HTTP 403 for a session without dbd. `WrapWithPresenter` appends the same hint to errors carrying Slack session-failure codes (`invalid_auth`, `not_authed`, `token_revoked`, `token_expired`, `account_inactive`) unless the message already names a recovery command.

When slackcli launches Chromium to renew, it writes a notice to stderr as it happens, such as `dbd cookie expired. Refreshing...` followed by `dbd cookie refreshed (valid until 15:04).` `WrapWithPresenter` and `live` enable these notices through `session.SetProgressWriter` in plain-text mode only; `--json` keeps stderr for errors.

`auth status`, `auth workspaces`, and setup's existing-session check deliberately use the static client. They report state without launching Chromium or changing Keychain.

`chromeUA` in `client.go` must match the Chrome major version in use.

## Markdown → mrkdwn conversion

`internal/slack/mrkdwn.go` implements `MarkdownToMrkdwn(text string) string`, a pure conversion function used by `send --md`. It uses `github.com/yuin/goldmark` (GFM-compliant AST parser, already a project dependency) to parse the input and walks the AST to emit Slack mrkdwn. This avoids the double-transformation hazards of regex-based approaches.

Conversion highlights:
- Headings → `*heading*` (bold)
- `**bold**` / `__bold__` → `*bold*`; `*italic*` → `_italic_`; `~~strike~~` → `~strike~`
- Links: `[text](url)` → `<url|text>`
- Fenced code blocks: language label stripped, content passed through verbatim
- Tables: rendered as box-drawing ASCII (fenced with ` ``` `)
- Thematic breaks (`---`) → `———`
- Bullet lists: `- item` / `* item` → `• item`
