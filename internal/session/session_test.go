package session

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cgrossde/slackcli/internal/browser"
	"github.com/cgrossde/slackcli/internal/keychain"
	"github.com/cgrossde/slackcli/internal/slack"
)

type fakeStore struct {
	entries map[string]keychain.Entry
	saveErr map[string]error
}

func (s *fakeStore) Load(workspace string) (keychain.Entry, error) {
	entry, ok := s.entries[workspace]
	if !ok {
		return keychain.Entry{}, keychain.ErrNotFound
	}
	return entry, nil
}

func (s *fakeStore) Save(entry keychain.Entry) error {
	if err := s.saveErr[entry.Workspace]; err != nil {
		return err
	}
	s.entries[entry.Workspace] = entry
	return nil
}

func (s *fakeStore) List() ([]keychain.Entry, []string, error) {
	entries := make([]keychain.Entry, 0, len(s.entries))
	for _, entry := range s.entries {
		entries = append(entries, entry)
	}
	return entries, nil, nil
}

func unlocked(context.Context) (func() error, error) {
	return func() error { return nil }, nil
}

func accepted(context.Context, string, slack.SessionCredentials) error {
	return nil
}

func TestCurrentRenewsExpiringDBDAndPropagatesEnterprise(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	expiresSoon := now.Add(time.Minute)
	active := keychain.Entry{
		Workspace: "one.slack.com", Token: "xoxc-one", Cookie: "old-d", DBDCookie: "old-dbd",
		DBDCookieExpiresAt: &expiresSoon, EnterpriseID: "E1",
	}
	sibling := keychain.Entry{
		Workspace: "two.slack.com", Token: "xoxc-two", Cookie: "different-d", DBDCookie: "different-dbd",
		EnterpriseID: "E1",
	}
	unrelated := keychain.Entry{Workspace: "other.slack.com", Token: "xoxc-other", Cookie: "other-d", EnterpriseID: "E2"}
	store := &fakeStore{entries: map[string]keychain.Entry{
		active.Workspace: active, sibling.Workspace: sibling, unrelated.Workspace: unrelated,
	}, saveErr: map[string]error{}}

	renewedExpiry := now.Add(30 * time.Minute)
	renewCalls := 0
	provider := &Provider{
		entry: active, store: store, acquire: unlocked, validate: accepted, now: func() time.Time { return now },
		renew: func(context.Context, string, browser.BrowserCookie, time.Duration) (browser.RenewedSession, error) {
			renewCalls++
			return browser.RenewedSession{
				Cookie:    "new-d",
				DBDCookie: browser.BrowserCookie{Value: "new-dbd", Domain: ".slack.com", Path: "/", ExpiresAt: renewedExpiry},
			}, nil
		},
	}

	credentials, err := provider.Current(context.Background())
	if err != nil {
		t.Fatalf("Current: %v", err)
	}
	if renewCalls != 1 {
		t.Fatalf("renew calls = %d, want 1", renewCalls)
	}
	if credentials.Cookie != "new-d" || credentials.DBDCookie != "new-dbd" {
		t.Fatalf("credentials = %+v, want renewed cookies", credentials)
	}
	gotSibling := store.entries[sibling.Workspace]
	if gotSibling.Cookie != "new-d" || gotSibling.DBDCookie != "new-dbd" || gotSibling.Token != sibling.Token {
		t.Fatalf("sibling = %+v, want propagated cookies with preserved token", gotSibling)
	}
	if got := store.entries[unrelated.Workspace].Cookie; got != "other-d" {
		t.Fatalf("unrelated cookie = %q, want unchanged", got)
	}
}

func TestCurrentDoesNotAssumeMissingDBDMeansDBSC(t *testing.T) {
	entry := keychain.Entry{Workspace: "legacy.slack.com", Token: "xoxc", Cookie: "xoxd"}
	store := &fakeStore{entries: map[string]keychain.Entry{entry.Workspace: entry}, saveErr: map[string]error{}}
	renewed := false
	provider := &Provider{
		entry: entry, store: store, acquire: unlocked, validate: accepted, now: time.Now,
		renew: func(context.Context, string, browser.BrowserCookie, time.Duration) (browser.RenewedSession, error) {
			renewed = true
			return browser.RenewedSession{}, nil
		},
	}

	credentials, err := provider.Current(context.Background())
	if err != nil {
		t.Fatalf("Current: %v", err)
	}
	if renewed {
		t.Fatal("Current renewed an entry with no evidence that DBSC is enabled")
	}
	if credentials.Cookie != entry.Cookie || credentials.DBDCookie != "" {
		t.Fatalf("credentials = %+v", credentials)
	}
}

func TestRefreshReusesCookiesRenewedByAnotherProcess(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	oldExpiry := now.Add(time.Minute)
	newExpiry := now.Add(30 * time.Minute)
	old := keychain.Entry{Workspace: "one.slack.com", Token: "xoxc", Cookie: "old-d", DBDCookie: "old-dbd", DBDCookieExpiresAt: &oldExpiry}
	latest := old
	latest.Cookie = "new-d"
	latest.DBDCookie = "new-dbd"
	latest.DBDCookieExpiresAt = &newExpiry
	store := &fakeStore{entries: map[string]keychain.Entry{old.Workspace: latest}, saveErr: map[string]error{}}
	provider := &Provider{
		entry: old, store: store, acquire: unlocked, validate: accepted, now: func() time.Time { return now },
		renew: func(context.Context, string, browser.BrowserCookie, time.Duration) (browser.RenewedSession, error) {
			t.Fatal("browser renewal should be skipped")
			return browser.RenewedSession{}, nil
		},
	}

	credentials, err := provider.Refresh(context.Background(), sessionCredentials(old))
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if credentials.DBDCookie != "new-dbd" {
		t.Fatalf("dbd = %q, want other process's renewed cookie", credentials.DBDCookie)
	}
}

func TestRefreshFailsWhenActiveEntryCannotBeSaved(t *testing.T) {
	now := time.Now()
	entry := keychain.Entry{Workspace: "one.slack.com", Token: "xoxc", Cookie: "old-d", DBDCookie: "old-dbd"}
	store := &fakeStore{
		entries: map[string]keychain.Entry{entry.Workspace: entry},
		saveErr: map[string]error{entry.Workspace: errors.New("keychain locked")},
	}
	provider := &Provider{
		entry: entry, store: store, acquire: unlocked, validate: accepted, now: func() time.Time { return now },
		renew: func(context.Context, string, browser.BrowserCookie, time.Duration) (browser.RenewedSession, error) {
			return browser.RenewedSession{Cookie: "new-d", DBDCookie: browser.BrowserCookie{Value: "new-dbd"}}, nil
		},
	}

	_, err := provider.Refresh(context.Background(), sessionCredentials(entry))
	if err == nil || !strings.Contains(err.Error(), "auth reauth --workspace one.slack.com") {
		t.Fatalf("Refresh error = %v, want reauth guidance", err)
	}
	if got := store.entries[entry.Workspace].Cookie; got != "old-d" {
		t.Fatalf("persisted cookie = %q, want old-d", got)
	}
}

func renewedTo(cookie, dbd string, expiresAt time.Time, calls *int) renewFunc {
	return func(context.Context, string, browser.BrowserCookie, time.Duration) (browser.RenewedSession, error) {
		*calls++
		return browser.RenewedSession{
			Cookie:    cookie,
			DBDCookie: browser.BrowserCookie{Value: dbd, ExpiresAt: expiresAt},
		}, nil
	}
}

func TestRefreshReusesRenewalByConcurrentRequest(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	old := keychain.Entry{Workspace: "one.slack.com", Token: "xoxc", Cookie: "old-d", DBDCookie: "old-dbd"}
	store := &fakeStore{entries: map[string]keychain.Entry{old.Workspace: old}, saveErr: map[string]error{}}
	renewCalls := 0
	provider := &Provider{
		entry: old, store: store, acquire: unlocked, validate: accepted, now: func() time.Time { return now },
		renew: renewedTo("new-d", "new-dbd", now.Add(30*time.Minute), &renewCalls),
	}
	rejected := sessionCredentials(old)

	// Several requests sent the old cookies and all got HTTP 403.
	for i := 0; i < 3; i++ {
		credentials, err := provider.Refresh(context.Background(), rejected)
		if err != nil {
			t.Fatalf("Refresh %d: %v", i, err)
		}
		if credentials.DBDCookie != "new-dbd" {
			t.Fatalf("Refresh %d dbd = %q, want new-dbd", i, credentials.DBDCookie)
		}
	}
	if renewCalls != 1 {
		t.Fatalf("renew calls = %d, want 1 shared renewal", renewCalls)
	}
}

func TestRefreshDoesNotSaveCookiesSlackRejects(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	old := keychain.Entry{Workspace: "one.slack.com", Token: "xoxc", Cookie: "old-d", DBDCookie: "old-dbd", EnterpriseID: "E1"}
	sibling := keychain.Entry{Workspace: "two.slack.com", Token: "xoxc-two", Cookie: "old-d", DBDCookie: "old-dbd", EnterpriseID: "E1"}
	store := &fakeStore{entries: map[string]keychain.Entry{old.Workspace: old, sibling.Workspace: sibling}, saveErr: map[string]error{}}
	renewCalls := 0
	provider := &Provider{
		entry: old, store: store, acquire: unlocked, now: func() time.Time { return now },
		renew: renewedTo("other-account-d", "other-dbd", now.Add(30*time.Minute), &renewCalls),
		validate: func(context.Context, string, slack.SessionCredentials) error {
			return errors.New("invalid_auth")
		},
	}

	_, err := provider.Refresh(context.Background(), sessionCredentials(old))
	if err == nil || !strings.Contains(err.Error(), "invalid_auth") || !strings.Contains(err.Error(), "auth reauth") {
		t.Fatalf("Refresh error = %v, want validation failure with reauth guidance", err)
	}
	for _, workspace := range []string{old.Workspace, sibling.Workspace} {
		if got := store.entries[workspace].Cookie; got != "old-d" {
			t.Fatalf("%s cookie = %q, want old-d kept", workspace, got)
		}
	}
}

func TestCurrentFallsBackToUnexpiredCookiesWhenRenewalFails(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	expiresAt := now.Add(90 * time.Second)
	entry := keychain.Entry{Workspace: "one.slack.com", Token: "xoxc", Cookie: "d", DBDCookie: "dbd", DBDCookieExpiresAt: &expiresAt}
	store := &fakeStore{entries: map[string]keychain.Entry{entry.Workspace: entry}, saveErr: map[string]error{}}
	provider := &Provider{
		entry: entry, store: store, acquire: unlocked, validate: accepted, now: func() time.Time { return now },
		renew: func(context.Context, string, browser.BrowserCookie, time.Duration) (browser.RenewedSession, error) {
			return browser.RenewedSession{}, errors.New("Chromium not found")
		},
	}

	credentials, err := provider.Current(context.Background())
	if err != nil {
		t.Fatalf("Current: %v, want fallback to still-valid cookies", err)
	}
	if credentials.DBDCookie != "dbd" {
		t.Fatalf("dbd = %q, want saved cookie", credentials.DBDCookie)
	}
}

func TestCurrentFailsWhenRenewalFailsAfterExpiry(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	expired := now.Add(-time.Minute)
	entry := keychain.Entry{Workspace: "one.slack.com", Token: "xoxc", Cookie: "d", DBDCookie: "dbd", DBDCookieExpiresAt: &expired}
	store := &fakeStore{entries: map[string]keychain.Entry{entry.Workspace: entry}, saveErr: map[string]error{}}
	provider := &Provider{
		entry: entry, store: store, acquire: unlocked, validate: accepted, now: func() time.Time { return now },
		renew: func(context.Context, string, browser.BrowserCookie, time.Duration) (browser.RenewedSession, error) {
			return browser.RenewedSession{}, errors.New("Chromium not found")
		},
	}

	if _, err := provider.Current(context.Background()); err == nil {
		t.Fatal("Current succeeded with an expired dbd and failed renewal")
	}
}

func TestRenewalNotices(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	expired := now.Add(-time.Minute)
	entry := keychain.Entry{Workspace: "one.slack.com", Token: "xoxc", Cookie: "d", DBDCookie: "dbd", DBDCookieExpiresAt: &expired}
	store := &fakeStore{entries: map[string]keychain.Entry{entry.Workspace: entry}, saveErr: map[string]error{}}
	renewCalls := 0
	var notices []string
	provider := &Provider{
		entry: entry, store: store, acquire: unlocked, validate: accepted, now: func() time.Time { return now },
		renew:  renewedTo("d2", "dbd2", now.Add(30*time.Minute), &renewCalls),
		notify: func(message string) { notices = append(notices, message) },
	}

	if _, err := provider.Current(context.Background()); err != nil {
		t.Fatalf("Current: %v", err)
	}
	if len(notices) != 2 || notices[0] != "dbd cookie expired. Refreshing..." || !strings.HasPrefix(notices[1], "dbd cookie refreshed") {
		t.Fatalf("notices = %q", notices)
	}

	// A second request reusing the renewal prints nothing.
	notices = nil
	if _, err := provider.Refresh(context.Background(), sessionCredentials(entry)); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if len(notices) != 0 {
		t.Fatalf("notices = %q, want none when reusing a renewal", notices)
	}
}

func TestRenewalReason(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	soon := now.Add(time.Minute)
	entry := keychain.Entry{DBDCookie: "dbd", DBDCookieExpiresAt: &soon}
	if got := renewalReason(entry, now, false); got != "dbd cookie expires soon. Refreshing..." {
		t.Fatalf("near expiry reason = %q", got)
	}
	if got := renewalReason(entry, now, true); got != "Slack rejected the dbd cookie. Refreshing..." {
		t.Fatalf("forced reason = %q", got)
	}
}
