# emoji

List the workspace's custom emoji via `emoji.list`. Read-only; no allowlist involved.

Standard emoji (`:+1:`, `:tada:`) are not listed. Every custom emoji is either an image or an alias for another emoji.

## Usage

```
slackcli emoji [flags]
```

## Flags

```
      --json               Output as NDJSON (one object per line)
  -w, --workspace string   Workspace (default: stored default)
  -h, --help               help for emoji
```

## Output format

Entries are sorted by name.

### Plain text (default)

One emoji per line, name and value separated by a tab. Aliases keep Slack's `alias:<target>` form:

```
approved	https://emoji.slack-edge.com/T0EXAMPLE/approved/abc123.png
party-parrot	https://emoji.slack-edge.com/T0EXAMPLE/party-parrot/def456.gif
thumbsup_all	alias:+1

--- 3 custom emoji (1 alias)
```

Large workspaces exceed the presenter's line limit; the full list goes to the overflow file. Use `--json` for machine consumption.

### JSON (`--json`)

One object per emoji:

```json
{"name":"approved","url":"https://emoji.slack-edge.com/T0EXAMPLE/approved/abc123.png"}
{"name":"thumbsup_all","alias_for":"+1"}
```

| Field | Type | Notes |
|---|---|---|
| `name` | string | Emoji name without colons, as used in message text (`:gh_approve:`) and reaction names |
| `url` | string | Image URL; omitted for aliases |
| `alias_for` | string | Target emoji name; omitted for images. The target is a standard emoji (`+1`) or another custom emoji — resolve it against both sets. |

No pagination trailer: `emoji.list` returns the whole set in one response. In JSON mode the presenter footer is suppressed.

## Implementation notes

- `ListEmoji` in `internal/slack/emoji.go` posts to `https://<workspace>/api/emoji.list` with the session token, so Enterprise Grid workspaces route to their own shard.
