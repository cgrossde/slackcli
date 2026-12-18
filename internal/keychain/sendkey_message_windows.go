//go:build windows

package keychain

const sendKeyUnsupportedMessage = "the send key is not available on Windows (no binary-bound credential store); sends stay limited to the write allowlist"
