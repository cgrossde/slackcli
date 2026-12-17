package slack

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestListEmoji(t *testing.T) {
	srv, workspace := channelsTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/emoji.list" {
			t.Errorf("path: got %q, want /api/emoji.list", r.URL.Path)
		}
		if err := r.ParseForm(); err != nil || r.PostForm.Get("token") != "xoxc-test" {
			t.Errorf("token: got %q (parse err %v)", r.PostForm.Get("token"), err)
		}
		_, _ = w.Write([]byte(`{"ok":true,"emoji":{
			"thumbsup_all":"alias:+1",
			"gh_approve":"https://emoji.slack-edge.com/T1/gh_approve/abc.png",
			"approve_too":"alias:gh_approve"}}`))
	}))

	got, err := newChannelsClient(srv).ListEmoji(context.Background(), workspace)
	if err != nil {
		t.Fatalf("ListEmoji: %v", err)
	}
	want := []Emoji{
		{Name: "approve_too", AliasFor: "gh_approve"},
		{Name: "gh_approve", URL: "https://emoji.slack-edge.com/T1/gh_approve/abc.png"},
		{Name: "thumbsup_all", AliasFor: "+1"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
}

func TestListEmoji_apiError(t *testing.T) {
	srv, workspace := channelsTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"ok":false,"error":"invalid_auth"}`))
	}))

	_, err := newChannelsClient(srv).ListEmoji(context.Background(), workspace)
	if err == nil || !strings.Contains(err.Error(), "emoji.list: invalid_auth") {
		t.Fatalf("got %v, want emoji.list: invalid_auth", err)
	}
}
