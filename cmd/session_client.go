package cmd

import (
	"github.com/cgrossde/slackcli/internal/keychain"
	"github.com/cgrossde/slackcli/internal/session"
	"github.com/cgrossde/slackcli/internal/slack"
)

func newSessionClient(entry keychain.Entry) *slack.Client {
	return session.NewClient(entry)
}
