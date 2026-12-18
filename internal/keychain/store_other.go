//go:build !windows

package keychain

// platformStore picks the macOS store: binary-bound for signed releases,
// the `security` CLI otherwise (see selectStore).
func platformStore() secretStore { return selectStore(boundService, legacyService) }
