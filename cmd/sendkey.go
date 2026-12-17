// Package cmd — sendkey.go implements the send key: `auth send-key` creates,
// rotates or clears it, and sendKeyGrant lets send and react write to a
// conversation outside the write allowlist when the caller presents it.
//
// The key reaches slackcli only through the SLACKCLI_SEND_KEY environment
// variable, read once in main.go and passed to the send and react commands.
// Without it (or with a wrong key) both commands behave exactly as before.
package cmd

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"

	"github.com/spf13/cobra"

	"github.com/cgrossde/slackcli/internal/keychain"
	"github.com/cgrossde/slackcli/internal/presence"
	"github.com/cgrossde/slackcli/internal/slack"
)

// sendKeyBytes is the length of a send key before base64url encoding.
const sendKeyBytes = 32

const (
	sendKeyCreateReason = "slackcli wants to create a new Slack send key. Approve only if you started this yourself."
	sendKeyClearReason  = "slackcli wants to remove the Slack send key. Approve only if you started this yourself."
)

// sendKeyStore is the subset of keychain operations used for the send key.
type sendKeyStore interface {
	Load() (string, error) // keychain.ErrNotFound when none is stored
	Save(key string) error
	Delete() error // keychain.ErrNotFound when none is stored
}

type realSendKeyStore struct{}

func (realSendKeyStore) Load() (string, error) { return keychain.LoadSendKey() }
func (realSendKeyStore) Save(key string) error { return keychain.SaveSendKey(key) }
func (realSendKeyStore) Delete() error         { return keychain.DeleteSendKey() }

// confirmPresence asks the user to approve an action; nil means approved.
type confirmPresence func(reason string) error

// SendKeyFlags holds the parsed flag values for auth send-key.
type SendKeyFlags struct {
	Rotate bool
	Clear  bool
}

// newSendKeyCmd builds the hidden "auth send-key" command. stdoutIsTerminal
// reports whether the key would be printed to a terminal.
func newSendKeyCmd(stdoutIsTerminal bool) *cobra.Command {
	var flags SendKeyFlags
	c := &cobra.Command{
		Use:    "send-key",
		Short:  "Create, rotate or clear the send key",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			out, err := AuthSendKey(realSendKeyStore{}, presence.Confirm, flags, stdoutIsTerminal)
			if out != "" {
				fmt.Fprint(c.OutOrStdout(), out)
			}
			return err
		},
	}
	c.Flags().BoolVar(&flags.Rotate, "rotate", false, "Replace the existing send key")
	c.Flags().BoolVar(&flags.Clear, "clear", false, "Remove the send key")
	return c
}

// AuthSendKey is the Layer 1 implementation for auth send-key. Every change
// requires confirm to approve first; a refusal leaves the stored key as is.
func AuthSendKey(store sendKeyStore, confirm confirmPresence, flags SendKeyFlags, stdoutIsTerminal bool) (string, error) {
	if flags.Rotate && flags.Clear {
		return "", errors.New("auth send-key: --rotate and --clear are mutually exclusive")
	}

	_, err := store.Load()
	exists := err == nil
	if err != nil && !errors.Is(err, keychain.ErrNotFound) {
		return "", fmt.Errorf("auth send-key: %w", err)
	}

	if flags.Clear {
		if !exists {
			return "No send key stored.\n", nil
		}
		if err := confirm(sendKeyClearReason); err != nil {
			return "", fmt.Errorf("auth send-key: not approved (%v); the send key is unchanged", err)
		}
		if err := store.Delete(); err != nil && !errors.Is(err, keychain.ErrNotFound) {
			return "", fmt.Errorf("auth send-key: %w", err)
		}
		return "Send key removed. Callers presenting it are limited to the write allowlist again.\n", nil
	}

	if !stdoutIsTerminal {
		return "", errors.New("auth send-key: stdout is not a terminal; run it yourself in a terminal so the key is not captured by another program")
	}
	if exists && !flags.Rotate {
		return "", errors.New("auth send-key: a send key already exists; pass --rotate to replace it (the current key stops working) or --clear to remove it")
	}
	if err := confirm(sendKeyCreateReason); err != nil {
		return "", fmt.Errorf("auth send-key: not approved (%v); the send key is unchanged", err)
	}

	raw := make([]byte, sendKeyBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("auth send-key: generating key: %w", err)
	}
	key := base64.RawURLEncoding.EncodeToString(raw)
	if err := store.Save(key); err != nil {
		return "", fmt.Errorf("auth send-key: %w", err)
	}
	return key + "\n" + "Send key saved to the Keychain. It is shown only this once; give it to the tool that needs it.\n", nil
}

// sendKeyGrant decides whether a presented send key unlocks a conversation
// outside the write allowlist for send and react.
type sendKeyGrant struct {
	presented string                 // value of SLACKCLI_SEND_KEY; empty = no key
	stored    func() (string, error) // loads the stored key; called only when needed
}

// newSendKeyGrant returns the production grant for a presented key.
func newSendKeyGrant(presented string) sendKeyGrant {
	return sendKeyGrant{presented: presented, stored: keychain.LoadSendKey}
}

// apply grants client write access to channelID when the presented key is
// valid and channelID is a conversation ID that is not already allowlisted.
// It never returns an error: a missing or wrong key leaves the allowlist
// check, and its error text, unchanged.
func (g sendKeyGrant) apply(client *slack.Client, channelID string) {
	if g.allows(channelID) {
		client.AllowConversation(channelID)
	}
}

func (g sendKeyGrant) allows(channelID string) bool {
	if g.presented == "" || slack.IsWriteAllowed(channelID) || !isConversationID(channelID) {
		return false
	}
	stored, err := g.stored()
	if err != nil {
		slog.Debug("send key not accepted", "reason", err)
		return false
	}
	if !sendKeyMatches(g.presented, stored) {
		slog.Debug("send key not accepted", "reason", "mismatch")
		return false
	}
	return true
}

// sendKeyMatches compares two encoded keys in constant time. Both must decode
// to exactly sendKeyBytes bytes, so empty or malformed values never match.
func sendKeyMatches(presented, stored string) bool {
	p, perr := base64.RawURLEncoding.DecodeString(presented)
	s, serr := base64.RawURLEncoding.DecodeString(stored)
	if perr != nil || serr != nil || len(p) != sendKeyBytes || len(s) != sendKeyBytes {
		return false
	}
	return subtle.ConstantTimeCompare(p, s) == 1
}

// isConversationID reports whether s is an existing conversation's ID:
// a channel (C), DM (D) or private channel / group DM (G). Channel names and
// user IDs are rejected so the send key can never open a new DM.
func isConversationID(s string) bool {
	if len(s) < 2 {
		return false
	}
	switch s[0] {
	case 'C', 'D', 'G':
	default:
		return false
	}
	return looksLikeChannelID(s)
}
