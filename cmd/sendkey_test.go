// Package cmd — sendkey_test.go tests auth send-key and the send key grant
// with a fake store and presence stub; no Keychain or network is touched.
package cmd

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"github.com/cgrossde/slackcli/internal/keychain"
	"github.com/cgrossde/slackcli/internal/slack"
)

type fakeSendKeyStore struct {
	key     string
	has     bool
	loadErr error
	saves   int
	deletes int
}

func (f *fakeSendKeyStore) Load() (string, error) {
	if f.loadErr != nil {
		return "", f.loadErr
	}
	if !f.has {
		return "", keychain.ErrNotFound
	}
	return f.key, nil
}

func (f *fakeSendKeyStore) Save(key string) error {
	f.saves++
	f.key, f.has = key, true
	return nil
}

func (f *fakeSendKeyStore) Delete() error {
	f.deletes++
	f.key, f.has = "", false
	return nil
}

// presenceStub records the reasons it was asked about and answers with err.
type presenceStub struct {
	reasons []string
	err     error
}

func (p *presenceStub) confirm(reason string) error {
	p.reasons = append(p.reasons, reason)
	return p.err
}

func testKey(b byte) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strings.Repeat(string(b), sendKeyBytes)))
}

func TestAuthSendKey_createApproved(t *testing.T) {
	store := &fakeSendKeyStore{}
	p := &presenceStub{}
	out, err := AuthSendKey(store, p.confirm, SendKeyFlags{}, true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	printed := strings.SplitN(out, "\n", 2)[0]
	if store.saves != 1 || store.key != printed {
		t.Fatalf("saved %q (%d saves), printed %q", store.key, store.saves, printed)
	}
	if !sendKeyMatches(printed, store.key) {
		t.Error("printed key does not verify against the stored key")
	}
	if len(p.reasons) != 1 || p.reasons[0] != sendKeyCreateReason {
		t.Errorf("presence reasons = %q", p.reasons)
	}
}

func TestAuthSendKey_refusals(t *testing.T) {
	cases := []struct {
		name          string
		store         *fakeSendKeyStore
		presenceErr   error
		flags         SendKeyFlags
		terminal      bool
		wantPresence  bool
		wantErrSubstr string
	}{
		{"denied", &fakeSendKeyStore{}, errors.New("canceled by user"), SendKeyFlags{}, true, true, "the send key is unchanged"},
		{"existing without rotate", &fakeSendKeyStore{key: testKey('a'), has: true}, nil, SendKeyFlags{}, true, false, "--rotate"},
		{"not a terminal", &fakeSendKeyStore{}, nil, SendKeyFlags{}, false, false, "not a terminal"},
		{"unsigned build", &fakeSendKeyStore{loadErr: keychain.ErrSendKeyUnsupported}, nil, SendKeyFlags{}, true, false, "signed slackcli release"},
		{"unsigned build clear", &fakeSendKeyStore{loadErr: keychain.ErrSendKeyUnsupported}, nil, SendKeyFlags{Clear: true}, true, false, "signed slackcli release"},
		{"rotate and clear", &fakeSendKeyStore{}, nil, SendKeyFlags{Rotate: true, Clear: true}, true, false, "mutually exclusive"},
		{"clear denied", &fakeSendKeyStore{key: testKey('a'), has: true}, errors.New("canceled by user"), SendKeyFlags{Clear: true}, true, true, "the send key is unchanged"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := tc.store.key
			p := &presenceStub{err: tc.presenceErr}
			_, err := AuthSendKey(tc.store, p.confirm, tc.flags, tc.terminal)
			if err == nil || !strings.Contains(err.Error(), tc.wantErrSubstr) {
				t.Fatalf("error = %v, want containing %q", err, tc.wantErrSubstr)
			}
			if tc.store.saves != 0 || tc.store.deletes != 0 || tc.store.key != before {
				t.Errorf("store changed: saves=%d deletes=%d", tc.store.saves, tc.store.deletes)
			}
			if got := len(p.reasons) > 0; got != tc.wantPresence {
				t.Errorf("presence asked = %v, want %v", got, tc.wantPresence)
			}
		})
	}
}

func TestAuthSendKey_rotate(t *testing.T) {
	old := testKey('a')
	store := &fakeSendKeyStore{key: old, has: true}
	p := &presenceStub{}
	if _, err := AuthSendKey(store, p.confirm, SendKeyFlags{Rotate: true}, true); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if store.key == old || sendKeyMatches(old, store.key) {
		t.Error("rotate kept the old key")
	}
}

func TestAuthSendKey_clear(t *testing.T) {
	store := &fakeSendKeyStore{key: testKey('a'), has: true}
	p := &presenceStub{}
	// Clearing prints nothing secret, so it works without a terminal.
	if _, err := AuthSendKey(store, p.confirm, SendKeyFlags{Clear: true}, false); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if store.has || store.deletes != 1 {
		t.Errorf("key not removed: has=%v deletes=%d", store.has, store.deletes)
	}
	if len(p.reasons) != 1 || p.reasons[0] != sendKeyClearReason {
		t.Errorf("presence reasons = %q", p.reasons)
	}

	// Nothing stored: no prompt, success.
	p = &presenceStub{}
	out, err := AuthSendKey(store, p.confirm, SendKeyFlags{Clear: true}, false)
	if err != nil || !strings.Contains(out, "No send key stored") || len(p.reasons) != 0 {
		t.Errorf("clear without key: out=%q err=%v prompts=%d", out, err, len(p.reasons))
	}
}

func TestSendKeyGrant_allows(t *testing.T) {
	slack.AllowedWriteChannels["CALLOWED"] = true
	t.Cleanup(func() { delete(slack.AllowedWriteChannels, "CALLOWED") })

	valid := testKey('k')
	cases := []struct {
		name      string
		presented string
		stored    string
		storedErr error
		channel   string
		want      bool
		wantLoad  bool
	}{
		{"valid key, DM", valid, valid, nil, "DALICE", true, true},
		{"valid key, channel", valid, valid, nil, "CTEAM", true, true},
		{"valid key, group", valid, valid, nil, "GTEAM", true, true},
		{"wrong key", testKey('x'), valid, nil, "DALICE", false, true},
		{"no key presented", "", valid, nil, "DALICE", false, false},
		{"no stored key", valid, "", keychain.ErrNotFound, "DALICE", false, true},
		{"unsigned build", valid, "", keychain.ErrSendKeyUnsupported, "DALICE", false, true},
		{"short equal keys", "alice", "alice", nil, "DALICE", false, true},
		{"already allowlisted", valid, valid, nil, "CALLOWED", false, false},
		{"user ID", valid, valid, nil, "UALICE", false, false},
		{"enterprise user ID", valid, valid, nil, "WALICE", false, false},
		{"channel name", valid, valid, nil, "general", false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			loads := 0
			g := sendKeyGrant{presented: tc.presented, stored: func() (string, error) {
				loads++
				return tc.stored, tc.storedErr
			}}
			if got := g.allows(tc.channel); got != tc.want {
				t.Errorf("allows(%q) = %v, want %v", tc.channel, got, tc.want)
			}
			if (loads > 0) != tc.wantLoad {
				t.Errorf("stored key loaded %d times, want load=%v", loads, tc.wantLoad)
			}
		})
	}
}
