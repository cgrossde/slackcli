// Package slack — emoji.go wraps emoji.list, which returns the workspace's
// custom emoji as a name → value map. A value is either an image URL or
// "alias:<target>", where target is a standard or another custom emoji.
package slack

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
)

// emojiListURL is posted to on the workspace host so Enterprise Grid
// workspaces route to the correct shard.
const emojiListURL = "https://%s/api/emoji.list"

// aliasPrefix marks an emoji.list value that points at another emoji.
const aliasPrefix = "alias:"

// Emoji is one custom emoji. Exactly one of URL and AliasFor is set.
type Emoji struct {
	Name     string
	URL      string
	AliasFor string
}

// ListEmoji returns every custom emoji of workspace (a bare host such as
// "myorg.slack.com"), sorted by name.
func (c *Client) ListEmoji(ctx context.Context, workspace string) ([]Emoji, error) {
	form := url.Values{}
	form.Set("token", c.token)

	endpoint := fmt.Sprintf(emojiListURL, workspace)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("emoji.list: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("emoji.list: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("emoji.list: read response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("emoji.list: HTTP %d: %s", resp.StatusCode, body)
	}

	var result struct {
		OK    bool              `json:"ok"`
		Error string            `json:"error"`
		Emoji map[string]string `json:"emoji"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("emoji.list: parse response: %w", err)
	}
	if !result.OK {
		return nil, slackError("emoji.list", result.Error)
	}

	emoji := make([]Emoji, 0, len(result.Emoji))
	for name, value := range result.Emoji {
		e := Emoji{Name: name}
		if target, ok := strings.CutPrefix(value, aliasPrefix); ok {
			e.AliasFor = target
		} else {
			e.URL = value
		}
		emoji = append(emoji, e)
	}
	sort.Slice(emoji, func(i, j int) bool { return emoji[i].Name < emoji[j].Name })
	return emoji, nil
}
