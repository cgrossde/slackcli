// Package slack — send_grant_test.go tests AllowConversation: a granted
// conversation is writable for send and react only, against an httptest stub.
package slack

import (
	"net/http"
	"sync/atomic"
	"testing"
)

func TestAllowConversation(t *testing.T) {
	var calls atomic.Int32
	ok := func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		sendJSONReply(w, map[string]any{"ok": true, "channel": "DALICE", "ts": "1718197925.001234"})
	}
	srv := sendTestServer(map[string]http.HandlerFunc{
		"/chat.postMessage":           ok,
		"/reactions.add":              ok,
		"/reactions.remove":           ok,
		"/chat.delete":                ok,
		"/chat.getPermalink":          ok,
		"/files.getUploadURLExternal": ok,
	})
	defer srv.Close()
	c := newSendClient(srv)

	// Not granted yet: today's error text, no API call.
	if _, _, err := c.SendMessage("DALICE", "hi", "", false); err == nil || err.Error() != `send: channel "DALICE" is not in the write allowlist` {
		t.Fatalf("ungranted SendMessage error = %v", err)
	}

	c.AllowConversation("DALICE")

	if _, _, err := c.SendMessage("DALICE", "hi", "1718197925.000001", false); err != nil {
		t.Errorf("granted SendMessage: %v", err)
	}
	if err := c.AddReaction("DALICE", "1718197925.001234", "thumbsup"); err != nil {
		t.Errorf("granted AddReaction: %v", err)
	}
	if err := c.RemoveReaction("DALICE", "1718197925.001234", "thumbsup"); err != nil {
		t.Errorf("granted RemoveReaction: %v", err)
	}
	if got := calls.Load(); got != 3 {
		t.Fatalf("API calls after granted send/react = %d, want 3", got)
	}

	// The grant covers exactly one conversation and only send/react.
	if _, _, err := c.SendMessage("DBOB", "hi", "", false); err == nil {
		t.Error("SendMessage to another conversation succeeded")
	}
	if _, _, err := c.DeleteMessage("DALICE", "1718197925.001234"); err == nil {
		t.Error("DeleteMessage on granted conversation succeeded")
	}
	if _, _, err := c.ForwardMessage("myorg.slack.com", "C0B3PCPL0CF", "1718197925.001234", "DALICE", "", false); err == nil {
		t.Error("ForwardMessage to granted conversation succeeded")
	}
	if _, _, err := c.CreateSnippet(CreateSnippetParams{Channel: "DALICE", Content: "x"}); err == nil {
		t.Error("CreateSnippet in granted conversation succeeded")
	}
	if got := calls.Load(); got != 3 {
		t.Errorf("API calls after rejected writes = %d, want 3", got)
	}
}
