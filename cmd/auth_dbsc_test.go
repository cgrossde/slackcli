package cmd

import (
	"strings"
	"testing"
	"time"

	"github.com/cgrossde/slackcli/internal/keychain"
)

func TestFormatDBSCStatusReportsRemainingLifetime(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	expires := now.Add(18 * time.Minute)
	entry := keychain.Entry{DBDCookie: "bound", DBDCookieExpiresAt: &expires}

	got := formatDBSCStatus(entry, now, true)
	for _, want := range []string{"DBSC active", "accepted by Slack", "expires in 18m0s", expires.Format(time.RFC3339)} {
		if !strings.Contains(got, want) {
			t.Fatalf("status %q does not contain %q", got, want)
		}
	}
}

func TestFormatDBSCStatusDoesNotCallMissingCookieDisabled(t *testing.T) {
	got := formatDBSCStatus(keychain.Entry{}, time.Now(), false)
	if got != "DBSC not detected" {
		t.Fatalf("status = %q, want DBSC not detected", got)
	}
}

func TestFormatDBSCStatusExplainsExpiredCookieRenewal(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	expires := now.Add(-2 * time.Minute)
	got := formatDBSCStatus(keychain.Entry{DBDCookie: "bound", DBDCookieExpiresAt: &expires}, now, false)
	if !strings.Contains(got, "expired 2m0s ago") || !strings.Contains(got, "next normal command will renew automatically") {
		t.Fatalf("status = %q, want expiry and automatic-renewal guidance", got)
	}
}
