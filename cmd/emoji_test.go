package cmd

import (
	"testing"

	"github.com/cgrossde/slackcli/internal/slack"
)

func TestFormatEmojiJSON(t *testing.T) {
	got := formatEmojiJSON([]slack.Emoji{
		{Name: "gh_approve", URL: "https://emoji.slack-edge.com/T1/gh_approve/abc.png"},
		{Name: "thumbsup_all", AliasFor: "+1"},
	})
	want := `{"name":"gh_approve","url":"https://emoji.slack-edge.com/T1/gh_approve/abc.png"}` + "\n" +
		`{"name":"thumbsup_all","alias_for":"+1"}` + "\n"
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestFormatEmojiJSON_empty(t *testing.T) {
	if got := formatEmojiJSON(nil); got != "" {
		t.Errorf("got %q, want empty output", got)
	}
}
