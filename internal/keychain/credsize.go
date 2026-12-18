package keychain

import "fmt"

// credentialBlobMaxSize is CRED_MAX_CREDENTIAL_BLOB_SIZE: the largest secret
// Windows Credential Manager accepts for one generic credential.
const credentialBlobMaxSize = 2560

// The realistic maximal Entry test measures 1,070 bytes, leaving 1,490 bytes
// of headroom below the 2,560-byte Windows Credential Manager limit.

// validateSecretSize rejects secrets Credential Manager would refuse, naming
// the profile so the error is actionable.
func validateSecretSize(profile, secret string) error {
	if len(secret) > credentialBlobMaxSize {
		return fmt.Errorf("credential for profile %q exceeds the Windows Credential Manager limit of %d bytes", profile, credentialBlobMaxSize)
	}
	return nil
}
