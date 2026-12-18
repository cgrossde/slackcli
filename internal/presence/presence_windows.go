//go:build windows

// Package presence asks the person at the Mac to confirm an action through
// LocalAuthentication; Windows has no supported equivalent in slackcli.
package presence

import "errors"

// Confirm fails closed on Windows because Windows Hello integration is not
// available. Send/react allowlisted operations remain unaffected.
func Confirm(string) error {
	return errors.New("user presence check is not available on Windows (Windows Hello is not supported); the send key cannot be used")
}
