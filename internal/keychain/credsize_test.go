package keychain

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestCredentialEntryFitsWindowsLimit(t *testing.T) {
	entry := Entry{
		Workspace:          "acme-enterprise.slack.com",
		Token:              "xoxc-" + strings.Repeat("t", 105),
		Cookie:             "xoxd-" + strings.Repeat("d", 340),
		DBDCookie:          strings.Repeat("b", 240),
		DBDCookieDomain:    ".slack.com",
		DBDCookiePath:      "/",
		DBDCookieExpiresAt: func() *time.Time { v := time.Date(2027, 1, 15, 12, 0, 0, 0, time.UTC); return &v }(),
		SavedAt:            time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC),
		EnterpriseID:       "E0123456789",
		TeamID:             "T0123456789",
		GridWorkspaces: []string{
			"acme.slack.com",
			"acme-dev.slack.com",
			"acme-ops.slack.com",
			"acme-security.slack.com",
		},
	}
	payload, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("realistic maximal Entry JSON size: %d bytes (headroom: %d bytes)", len(payload), credentialBlobMaxSize-len(payload))
	if err := validateSecretSize(entry.Workspace, string(payload)); err != nil {
		t.Fatal(err)
	}
}

func TestValidateSecretSize(t *testing.T) {
	for _, tt := range []struct {
		name    string
		secret  string
		wantErr bool
	}{
		{name: "at limit", secret: strings.Repeat("x", credentialBlobMaxSize)},
		{name: "over limit", secret: strings.Repeat("x", credentialBlobMaxSize+1), wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := validateSecretSize("prod", tt.secret)
			if (err != nil) != tt.wantErr {
				t.Fatalf("validateSecretSize() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr && !strings.Contains(err.Error(), `profile "prod"`) {
				t.Fatalf("error %q does not name profile", err)
			}
		})
	}
}
