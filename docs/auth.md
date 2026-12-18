# auth

The auth command group manages authentication with Slack workspaces. Credentials are stored in the macOS Keychain or Windows Credential Manager and reused across CLI invocations.

## auth login

Log in to a Slack workspace and save the session credentials.

Usage:

```
slackcli auth login --workspace <name>
```

Flags:

- `--workspace` (required) — Slack workspace name or domain. Normalised to bare domain (e.g. myorg → myorg.slack.com, https://myorg.slack.com/client/... → myorg.slack.com).

Process:

- Uses the Chrome DevTools Protocol (CDP), which is supported by Chromium-based browsers. Searches for Chrome, Edge, Chromium, Brave, Vivaldi, and Opera in known application locations and on `PATH`. `SLACKCLI_BROWSER` overrides the binary path or command name; the legacy `CHROME_APP` variable is also supported.
- Browser profile persists at `~/.config/slackcli/chrome-profile` (override with `SLACKCLI_BROWSER_PROFILE`; `SLACKCLI_CHROME_PROFILE` remains supported) so you only need to log in once; subsequent runs reuse the saved session.
- If CDP port `9235` is already in use, the CLI reuses that browser instead of launching the selected browser. `SLACKCLI_BROWSER` selects the executable only when the port is free.
- To force the requested browser, quit the browser that owns port `9235` before login. Inspect the listener with `lsof -nP -iTCP:9235 -sTCP:LISTEN`; the CLI connects to CDP on `127.0.0.1:9235`.
- Opens a browser window at the workspace URL pointing to the login page. Log in normally; the CLI detects completion automatically.
- Extracts the xoxc token via CDP: `Runtime.evaluate` polls `localConfig_v2` in localStorage of every open Slack tab, so a workspace opened in a new tab is detected.
- Enterprise organizations (`--workspace acme.enterprise.slack.com`): after sign-in Slack shows the Workspace Directory, which holds no token. Once the tab is signed in on the organization host, the CLI opens a workspace itself, giving each step a few seconds: (1) `app.slack.com/client/<team_id>` for the workspace saved by the previous login, (2) `app.slack.com/client`, which reopens the browser profile's last workspace, (3) the first workspace listed in the directory. It never navigates while the tab is on a sign-in, SSO, or identity-provider page. Choosing a workspace by hand also works. Login saves the `auth.test` team ID when `client.userBoot` cannot map the organization host to a workspace, so the next reauth reopens the same workspace.
- Extracts Slack's `d` cookie and the optional DBSC-bound `dbd` cookie via `Network.getCookies`, including the `dbd` domain, path, and expiry.
- Calls `auth.test` with the extracted credentials before changing Keychain. Rejected credentials are not saved and do not replace a previous valid entry.
- Saves the token and cookies to the macOS Keychain or Windows Credential Manager as one generic-password/generic credential item keyed by workspace domain. macOS release builds use service `slackcli.bound`; development builds use `slackcli`. Windows uses Credential Manager target `slackcli:<workspace>`. See ARCHITECTURE.md → Authentication Flow.
- Keeps one entry per Enterprise organization: after a validated save, removes every other saved entry with the same `enterprise_id` (for example an older `acme.enterprise.slack.com` entry when the login saved `acme-eng.slack.com`) and prints a notice per removed workspace. A removed default moves to the new entry. Removal failures are printed as warnings with the `auth logout` command; the new credentials stay saved.
- Also calls `client.TeamID(ctx, workspace)` (via `client.userBoot`) and saves the per-workspace team ID (`team_id` field) to the Keychain entry.
- Closes a browser launched by slackcli through CDP `Browser.close` and waits for it to exit so profile-backed cookies and DBSC state are flushed. Force-kill is the timeout fallback.
- Timeout: 5 minutes. After 5 minutes, the operation aborts with an error.
- Ctrl+C cancels the login gracefully. Press Ctrl+C a second time to force termination after 3 seconds.

Examples:

```sh
SLACKCLI_BROWSER=microsoft-edge slackcli auth login --workspace myorg
SLACKCLI_BROWSER=/path/to/any-chromium-browser slackcli auth login --workspace myorg
```

## auth reauth

Re-authenticate interactively when the xoxc token, d cookie, browser profile, or account itself is no longer usable. Normal dbd expiry is renewed automatically and does not require this command.

Usage:

```
slackcli auth reauth --workspace <name>
```

Flags: Same as `auth login` (`--workspace` required).

Process:

- Opens the browser and repeats the login flow without deleting the current Keychain entry first.
- Replaces the saved entry only after Slack accepts the newly extracted credentials.
- Use when automatic DBSC renewal fails with a reauthentication hint, Slack invalidates xoxc/d, or you need to switch accounts for a workspace.

## auth status

Check Slack acceptance and DBSC lifetime for saved workspace credentials. This command is passive: it never launches Chromium or renews cookies.

Usage:

```
slackcli auth status [--workspace <name>]
```

Flags:

- `--workspace` (optional) — Show status of a single workspace. Omit to list all saved workspaces.

Process:

- For each saved workspace (or the specified workspace), calls `auth.test` with the saved credentials.
- Reports whether Slack accepts the session now.
- Reports `DBSC active` with the recorded dbd expiry and remaining lifetime, or `DBSC not detected` when no dbd was captured. Absence does not prove that an administrator disabled DBSC.

Output examples:

- Valid DBSC session: `  myorg.slack.com  VALID  (user: alice, team: My Org, saved 0s ago, DBSC active, accepted by Slack, dbd expires in 29m0s at 2026-12-02T11:33:04Z)`
- Valid session without captured DBSC: `  myorg.slack.com  VALID  (user: alice, team: My Org, saved 3h0m0s ago, DBSC not detected)`
- A locally expired dbd includes `next normal command will renew automatically`.
- Slack rejection reports `EXPIRED` plus `slackcli auth reauth --workspace myorg.slack.com`.
- A transport failure reports `UNKNOWN` with the local DBSC expiry when available.

Normal read/write commands renew a known dbd automatically within two minutes of expiry. An older entry without dbd is tried unchanged and is never renewed automatically; a Web API HTTP 403 for such an entry fails with `Run: slackcli auth reauth --workspace …`, which captures dbd. Any command whose error reports `invalid_auth`, `not_authed`, `token_revoked`, `token_expired`, or `account_inactive` gets the same reauth hint appended (text and `--json` stderr). slackcli never starts interactive reauthentication on its own. For an entry with dbd, an HTTP 403 from a Slack Web API call triggers headless renewal and one retry. In plain-text mode a renewal prints `dbd cookie expired. Refreshing...` (or the 403/near-expiry variant) to stderr.

## auth logout

Remove saved credentials for a workspace from the Keychain.

Usage:

```
slackcli auth logout --workspace <name>
```

Flags:

- `--workspace` (required) — Workspace to log out from.

Process:

- Deletes the Keychain entry for the workspace. No API call is made.
- If no entry exists for the workspace, prints a message and exits with status 0.

## auth default

Get or set the default workspace used when no `--workspace` flag is given.

Usage:

```
slackcli auth default [--workspace <name>]
```

Flags:

- `--workspace` (optional) — Workspace domain to set as default. Omit to print the resolved default.

Enterprise Grid: the default, like `--workspace`, may name any workspace in a saved organization (for example `acme-eng.slack.com` when credentials are saved for `acme.enterprise.slack.com`). Commands look for credentials in this order: the entry saved under that exact name; the saved entry whose `grid_workspaces` lists it (when several do, the default workspace's entry wins); the same after refreshing every saved entry's `grid_workspaces` from Slack (the refreshed lists are saved); the default workspace. When the stored default itself has no credentials and exactly one workspace is saved, commands use that workspace, make it the default, and print a notice. An explicit `--workspace` never changes the default. When nothing matches, the error lists the saved workspaces and the commands that fix it.

Behaviour:

- **With `--workspace`:** Canonicalises the name (e.g. myorg → myorg.slack.com) and stores it as the persistent default in the Keychain under account `__default__`.
- **Without `--workspace`:** Prints the currently resolved default workspace.
- **Resolution order when `--workspace` is not provided to other commands:**
  1. Stored default (set with this command)
  2. Single saved workspace (implicit when only one exists)
  3. Error — ambiguous; use `--workspace` or set a default

Examples:

```
slackcli auth default --workspace myorg
slackcli auth default
```


## auth workspaces

List all Enterprise Grid workspaces accessible with the saved credentials. Backfills grid metadata in the Keychain so that cross-workspace channel lookups (`read`, `history`) can scope retries to the correct grid.

Usage:

```
slackcli auth workspaces [--workspace <name>]
```

Flags:

- `--workspace` (optional) — Workspace whose token is used for the lookup. Omit to use the default workspace.

Process:

- Loads the saved credentials for the workspace.
- Calls `client.userBoot` to enumerate every workspace visible to the xoxc token.
- Updates the saved Keychain entry with the discovered workspace domains (`grid_workspaces` field).
- Prints the full list with IDs.

Output example:

```
Grid workspaces for myorg.slack.com (4 total):
  myorg-blue.slack.com   (id: T0AB1234)
  myorg-dev.slack.com    (id: T0CD5678)
  myorg-ops.slack.com    (id: T0EF9012)
  myorg-eng.slack.com    (id: T0GH3456)
```

This command is also run automatically at login time on Enterprise Grid accounts; `auth workspaces` is useful for backfilling metadata after upgrading from an older credential.

## auth send-key

Create, rotate, or clear the send key that lets a trusted local tool reply and react outside the write allowlist. The command is hidden from `--help`. Usage, rules, and threat model: [`send.md` → Send key](send.md#send-key).

Usage:

```
slackcli auth send-key [--rotate | --clear]
```

Flags:

- `--rotate` — Replace an existing key. Without it, creating refuses when a key exists.
- `--clear` — Remove the key. Prints `No send key stored.` and exits 0 when none exists.

Process:

- On Windows, refuses with a send-key-unavailable message because Credential Manager has no binary-bound access control; `send` and `react` remain limited to the write allowlist.
- On macOS, refuses on builds that cannot keep a binary-bound Keychain item (anything but the signed release), before asking for approval.
- Create and rotate refuse when stdout is not a terminal.
- Asks for Touch ID or the login password through LocalAuthentication (`LAPolicyDeviceOwnerAuthentication`). Cancel or failure exits non-zero and leaves the key unchanged.
- Create and rotate generate 32 random bytes (`crypto/rand`), store them base64url-encoded under account `__send_key__` in service `slackcli.bound`, and print the key once on the first output line on macOS.

## Implementation notes

The auth command is implemented across several files:

- `cmd/auth.go` contains Layer 1 pure functions: `AuthStatus`, `AuthLogout`, `AuthDefault`, `AuthWorkspaces`, `FormatEntryStatus`, `CanonicalDomain`.
- `main.go` defines `makeLoginRunE`, browser-credential validation, metadata discovery, and save ordering for login and reauth. A Slack rejection from `auth.test` leaves Keychain unchanged; when Slack cannot be reached, the extracted credentials are saved unvalidated with a warning and an `auth status` hint. Enterprise Grid and team-ID metadata remain best effort.
- `internal/browser/extractor.go` manages CDP session lifecycle and credential extraction from the browser environment (`Runtime.evaluate` for the xoxc token, `Network.getCookies` for the `d` and optional `dbd` cookies). It closes launched browsers through `Browser.close`. The `SLACKCLI_BROWSER`/`CHROME_APP` and `SLACKCLI_BROWSER_PROFILE`/`SLACKCLI_CHROME_PROFILE` env vars are read here.
- `internal/keychain/keychain.go` provides Keychain read, write, delete, and list operations. `Entry` carries `token`, `cookie`, optional `dbd_cookie` with domain/path/expiry metadata, `team_id`, `enterprise_id`, and `grid_workspaces`.
- `internal/session/session.go` coordinates proactive and HTTP-403-triggered dbd renewal, Keychain updates, Enterprise-wide cookie propagation, and the cross-process renewal lock. Auth inspection and setup remain passive.
- `internal/slack/session_transport.go` injects current cookies, sends cookies only to Slack hosts, retries one DBSC Web API HTTP 403 after renewal, and preserves request bodies for write retries.
- `internal/keychain/default.go` provides default workspace management: `SetDefault`, `GetDefault`, `DeleteDefault`, `ResolveDefault`. The default is stored as a Keychain item with service=`slackcli.bound` (signed release) or `slackcli` (dev builds), account=`__default__`, and value=workspace domain string. `DeleteDefault()` is a no-op when no default is stored.
- `cmd/sendkey.go` implements `auth send-key` (`AuthSendKey`) and the send key grant; `internal/keychain/sendkey.go` stores the key in the binary-bound store only; `internal/presence` wraps LocalAuthentication.
- `internal/slack/grid.go` implements `(*Client).GridWorkspaces(ctx, workspace)` which calls `client.userBoot` and returns `[]GridWorkspace{ID, Domain}`.

Workspace names and URLs are normalised to bare domains via the `CanonicalDomain` function.
