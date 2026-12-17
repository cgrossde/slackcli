// Package keychain — sendkey_test.go pins that test and development binaries
// can never hold a send key, so tests cannot reach a real bound item.
package keychain

import (
	"errors"
	"testing"
)

func TestSendKey_unsupportedOutsideSignedRelease(t *testing.T) {
	if _, err := LoadSendKey(); !errors.Is(err, ErrSendKeyUnsupported) {
		t.Errorf("LoadSendKey error = %v, want ErrSendKeyUnsupported", err)
	}
	if err := SaveSendKey("alice"); !errors.Is(err, ErrSendKeyUnsupported) {
		t.Errorf("SaveSendKey error = %v, want ErrSendKeyUnsupported", err)
	}
	if err := DeleteSendKey(); !errors.Is(err, ErrSendKeyUnsupported) {
		t.Errorf("DeleteSendKey error = %v, want ErrSendKeyUnsupported", err)
	}
}
