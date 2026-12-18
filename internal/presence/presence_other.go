//go:build (!darwin || !cgo) && !windows

// Package presence asks the person at the Mac to confirm an action through
// LocalAuthentication (Touch ID, or the login password as fallback).
package presence

import "errors"

// Confirm always fails: without macOS and cgo there is no LocalAuthentication
// binding, so actions that need user presence are refused.
func Confirm(string) error {
	return errors.New("user presence check needs macOS and a cgo build")
}
