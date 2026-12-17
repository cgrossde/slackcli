// Package keychain — sendkey.go stores the send key that lets a trusted
// caller write outside the write allowlist.
//
//	service  = "slackcli.bound"
//	account  = "__send_key__"
//	password = base64url-encoded random key
//
// Unlike credentials, the send key never goes through secrets(): it is read
// and written only through the binary-bound store. The legacy `security` CLI
// store is never consulted, so another program cannot plant a key there and
// have it migrated, and development builds cannot hold a key at all.
package keychain

import (
	"errors"
	"fmt"
)

const sendKeyAccount = "__send_key__"

// ErrSendKeyUnsupported is returned when this binary cannot keep a send key:
// only the Developer-ID-signed release build can create a Keychain item that
// other programs cannot read silently.
var ErrSendKeyUnsupported = errors.New("the send key needs the signed slackcli release build (Homebrew or GitHub release)")

func sendKeyStore() (secretStore, error) {
	if !bindingAvailable() {
		return nil, ErrSendKeyUnsupported
	}
	return frameworkStore{service: boundService}, nil
}

// LoadSendKey returns the stored send key. Returns ErrNotFound when none is
// stored and ErrSendKeyUnsupported on builds that cannot hold one.
func LoadSendKey() (string, error) {
	s, err := sendKeyStore()
	if err != nil {
		return "", err
	}
	key, err := s.get(sendKeyAccount)
	if errors.Is(err, ErrNotFound) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("keychain.LoadSendKey: %w", err)
	}
	return key, nil
}

// SaveSendKey stores key as the send key, replacing any existing one.
func SaveSendKey(key string) error {
	s, err := sendKeyStore()
	if err != nil {
		return err
	}
	if err := s.set(sendKeyAccount, key); err != nil {
		return fmt.Errorf("keychain.SaveSendKey: %w", err)
	}
	return nil
}

// DeleteSendKey removes the send key. Returns ErrNotFound when none is stored.
func DeleteSendKey() error {
	s, err := sendKeyStore()
	if err != nil {
		return err
	}
	err = s.del(sendKeyAccount)
	if errors.Is(err, ErrNotFound) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("keychain.DeleteSendKey: %w", err)
	}
	return nil
}
