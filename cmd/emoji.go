// Package cmd — emoji.go implements the "emoji" command.
//
// Layer 1: Emoji lists the workspace's custom emoji via emoji.list.
// Layer 2 wiring (presenter) is applied in main.go.
package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/cgrossde/slackcli/internal/slack"
)

// EmojiFlags holds parsed flag values for the emoji command.
type EmojiFlags struct {
	Workspace string
	JSON      bool
}

// emojiLister is the slack.Client surface the emoji command needs.
type emojiLister interface {
	ListEmoji(ctx context.Context, workspace string) ([]slack.Emoji, error)
}

// NewEmojiCmd builds the "emoji" Cobra command.
func NewEmojiCmd() *cobra.Command {
	var flags EmojiFlags

	cmd := &cobra.Command{
		Use:   "emoji",
		Short: "List the workspace's custom emoji",
		Long: `List every custom emoji of the workspace with its image URL, via emoji.list.

Aliases are printed with their target instead of a URL. The target is either
a standard emoji (alias:+1) or another custom emoji; resolve it yourself.
Standard emoji are not listed.

Credentials must already be saved (run: slackcli auth login).`,
		Example: `  slackcli emoji
  slackcli emoji --json
  slackcli emoji -w myorg.slack.com --json`,
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			out, err := Emoji(flags)
			if out != "" {
				fmt.Fprint(c.OutOrStdout(), out)
			}
			return err
		},
	}

	cmd.Flags().StringVarP(&flags.Workspace, "workspace", "w", "", "Workspace (default: stored default)")
	cmd.Flags().BoolVar(&flags.JSON, "json", false, "Output as NDJSON (one object per line)")
	return cmd
}

// Emoji is the Layer 1 implementation.
func Emoji(flags EmojiFlags) (string, error) {
	workspace, err := resolveWorkspace(flags.Workspace)
	if err != nil {
		return "", err
	}
	_, entry, err := loadCredentials(workspace)
	if err != nil {
		return "", err
	}
	return emojiList(context.Background(), newSessionClient(entry), workspace, flags.JSON)
}

// emojiList fetches and formats the custom emoji of workspace.
func emojiList(ctx context.Context, client emojiLister, workspace string, asJSON bool) (string, error) {
	emoji, err := client.ListEmoji(ctx, workspace)
	if err != nil {
		return "", fmt.Errorf("listing emoji: %w", err)
	}
	if asJSON {
		return formatEmojiJSON(emoji), nil
	}
	return formatEmojiPlain(emoji), nil
}

// formatEmojiJSON renders one NDJSON object per emoji: {name, url} for images,
// {name, alias_for} for aliases.
func formatEmojiJSON(emoji []slack.Emoji) string {
	type emojiJSON struct {
		Name     string `json:"name"`
		URL      string `json:"url,omitempty"`
		AliasFor string `json:"alias_for,omitempty"`
	}

	var sb strings.Builder
	for _, e := range emoji {
		line, _ := json.Marshal(emojiJSON{Name: e.Name, URL: e.URL, AliasFor: e.AliasFor})
		sb.Write(line)
		sb.WriteByte('\n')
	}
	return sb.String()
}

// formatEmojiPlain renders "name<TAB>url" or "name<TAB>alias:target" per line.
func formatEmojiPlain(emoji []slack.Emoji) string {
	if len(emoji) == 0 {
		return "No custom emoji found.\n"
	}

	var b strings.Builder
	aliases := 0
	for _, e := range emoji {
		if e.AliasFor != "" {
			aliases++
			fmt.Fprintf(&b, "%s\talias:%s\n", e.Name, e.AliasFor)
			continue
		}
		fmt.Fprintf(&b, "%s\t%s\n", e.Name, e.URL)
	}
	fmt.Fprintf(&b, "\n--- %d custom emoji (%d alias%s)\n", len(emoji), aliases, pluralES(aliases))
	return b.String()
}

func pluralES(n int) string {
	if n == 1 {
		return ""
	}
	return "es"
}
