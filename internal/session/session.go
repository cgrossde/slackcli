// Package session coordinates automatic renewal of Slack's DBSC-bound browser
// cookies between the Keychain, persistent Chromium profile, and Slack client.
package session

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"sync"
	"time"

	"github.com/cgrossde/slackcli/internal/browser"
	"github.com/cgrossde/slackcli/internal/filelock"
	"github.com/cgrossde/slackcli/internal/keychain"
	"github.com/cgrossde/slackcli/internal/slack"
)

const (
	expiryMargin = 2 * time.Minute
	lockTimeout  = 30 * time.Second
	// renewTimeout bounds how long Chromium may take to rotate dbd once the
	// workspace has loaded. renewBudget bounds the whole browser renewal,
	// including the profile lock and Chromium startup; it starts only after
	// the renewal lock is held, so waiting for another process does not eat
	// into it.
	renewTimeout = 20 * time.Second
	renewBudget  = 60 * time.Second
)

type credentialStore interface {
	Load(string) (keychain.Entry, error)
	Save(keychain.Entry) error
	List() ([]keychain.Entry, []string, error)
}

type keychainStore struct{}

func (keychainStore) Load(workspace string) (keychain.Entry, error) {
	return keychain.Load(workspace)
}
func (keychainStore) Save(entry keychain.Entry) error {
	return keychain.Save(entry)
}
func (keychainStore) List() ([]keychain.Entry, []string, error) {
	return keychain.List()
}

var (
	progressMu  sync.Mutex
	progressOut io.Writer
)

// SetProgressWriter sets where renewal notices such as "dbd cookie expired.
// Refreshing..." are written. Commands set it to stderr in plain-text mode and
// leave it nil in --json mode, where stderr carries errors only. A nil writer
// silences notices.
func SetProgressWriter(w io.Writer) {
	progressMu.Lock()
	defer progressMu.Unlock()
	progressOut = w
}

// Notify writes a user-facing notice through the progress writer: to stderr
// in plain-text mode, nowhere in --json mode.
func Notify(message string) {
	notifyProgress(message)
}

func notifyProgress(message string) {
	progressMu.Lock()
	defer progressMu.Unlock()
	if progressOut != nil {
		fmt.Fprintln(progressOut, message)
	}
}

type renewFunc func(context.Context, string, browser.BrowserCookie, time.Duration) (browser.RenewedSession, error)
type acquireFunc func(context.Context) (func() error, error)
type validateFunc func(ctx context.Context, token string, credentials slack.SessionCredentials) error

// Provider supplies mutable browser cookies to a session-aware Slack client.
type Provider struct {
	mu       sync.Mutex
	entry    keychain.Entry
	store    credentialStore
	renew    renewFunc
	acquire  acquireFunc
	validate validateFunc
	notify   func(string)
	now      func() time.Time
}

// NewClient creates a Slack client with transparent proactive and HTTP-403
// DBSC renewal for a saved Keychain entry.
func NewClient(entry keychain.Entry) *slack.Client {
	provider := NewProvider(entry)
	return slack.NewSessionClient(entry.Token, provider)
}

// NewProvider creates the production DBSC session provider for entry.
func NewProvider(entry keychain.Entry) *Provider {
	provider := &Provider{
		entry:    entry,
		store:    keychainStore{},
		renew:    browser.RenewDBD,
		validate: validateWithSlack,
		notify:   notifyProgress,
		now:      time.Now,
	}
	provider.acquire = provider.acquireRenewalLock
	return provider
}

// Current returns cookies for a request, renewing them first when a known DBSC
// expiry is within two minutes. Missing dbd metadata remains reactive because
// absence does not prove that the workspace has DBSC enabled. When proactive
// renewal fails while the saved dbd has not yet expired, the saved cookies are
// still returned: Slack accepts them until expiry, and a later HTTP 403 renews
// reactively.
func (p *Provider) Current(ctx context.Context) (slack.SessionCredentials, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	if !shouldRenew(p.entry, now) {
		return sessionCredentials(p.entry), nil
	}
	credentials, err := p.renewLocked(ctx, sessionCredentials(p.entry), false)
	if err != nil && p.entry.DBDCookieExpiresAt.After(now) {
		slog.Warn("proactive DBSC renewal failed; using saved cookies until they expire",
			"workspace", p.entry.Workspace, "expires_at", p.entry.DBDCookieExpiresAt.UTC(), "err", err)
		return sessionCredentials(p.entry), nil
	}
	return credentials, err
}

// Refresh forces DBSC renewal after Slack rejects a request with HTTP 403.
// rejected are the cookies that request used. When the provider already holds
// different cookies, another request renewed the session in the meantime and
// those cookies are returned without launching Chromium again.
func (p *Provider) Refresh(ctx context.Context, rejected slack.SessionCredentials) (slack.SessionCredentials, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if superseded(p.entry, rejected) {
		return sessionCredentials(p.entry), nil
	}
	return p.renewLocked(ctx, rejected, true)
}

func (p *Provider) renewLocked(ctx context.Context, rejected slack.SessionCredentials, force bool) (slack.SessionCredentials, error) {
	lockCtx, cancelLock := context.WithTimeout(ctx, lockTimeout)
	release, err := p.acquire(lockCtx)
	cancelLock()
	if err != nil {
		return slack.SessionCredentials{}, p.withReauthGuidance(fmt.Errorf("waiting for another Slack session renewal: %w", err))
	}
	defer release()

	latest, err := p.store.Load(p.entry.Workspace)
	if err != nil {
		return slack.SessionCredentials{}, p.withReauthGuidance(fmt.Errorf("reload credentials before renewal: %w", err))
	}
	now := p.now()
	if (superseded(latest, rejected) && usable(latest, now)) || (!force && !shouldRenew(latest, now)) {
		p.entry = latest
		return sessionCredentials(latest), nil
	}

	previous := browser.BrowserCookie{
		Value:  latest.DBDCookie,
		Domain: latest.DBDCookieDomain,
		Path:   latest.DBDCookiePath,
	}
	if latest.DBDCookieExpiresAt != nil {
		previous.ExpiresAt = *latest.DBDCookieExpiresAt
	}
	p.progress(renewalReason(latest, now, force))
	renewCtx, cancelRenew := context.WithTimeout(ctx, renewBudget)
	defer cancelRenew()
	renewed, err := p.renew(renewCtx, latest.Workspace, previous, renewTimeout)
	if err != nil {
		return slack.SessionCredentials{}, p.withReauthGuidance(fmt.Errorf("renew DBSC browser cookie: %w", err))
	}

	updated := latest
	updated.Cookie = renewed.Cookie
	updated.DBDCookie = renewed.DBDCookie.Value
	updated.DBDCookieDomain = renewed.DBDCookie.Domain
	updated.DBDCookiePath = renewed.DBDCookie.Path
	if renewed.DBDCookie.ExpiresAt.IsZero() {
		updated.DBDCookieExpiresAt = nil
	} else {
		expiresAt := renewed.DBDCookie.ExpiresAt
		updated.DBDCookieExpiresAt = &expiresAt
	}

	// The shared browser profile may hold cookies for a different account, or
	// Slack may refuse the renewed session. Check with Slack before replacing
	// saved credentials so a bad renewal never overwrites a working entry.
	if err := p.validate(renewCtx, updated.Token, sessionCredentials(updated)); err != nil {
		return slack.SessionCredentials{}, p.withReauthGuidance(fmt.Errorf("validate renewed cookies: %w", err))
	}

	savedAt := p.now().UTC()
	updated.SavedAt = savedAt
	if err := p.store.Save(updated); err != nil {
		return slack.SessionCredentials{}, p.withReauthGuidance(fmt.Errorf("save renewed credentials: %w", err))
	}

	p.entry = updated
	p.propagate(updated, savedAt)
	if updated.DBDCookieExpiresAt != nil {
		p.progress(fmt.Sprintf("dbd cookie refreshed (valid until %s).", updated.DBDCookieExpiresAt.Local().Format("15:04")))
	} else {
		p.progress("dbd cookie refreshed.")
	}
	return sessionCredentials(updated), nil
}

func (p *Provider) progress(message string) {
	if p.notify != nil {
		p.notify(message)
	}
}

// renewalReason explains why slackcli is about to launch Chromium.
func renewalReason(entry keychain.Entry, now time.Time, force bool) string {
	switch {
	case force:
		return "Slack rejected the dbd cookie. Refreshing..."
	case entry.DBDCookieExpiresAt != nil && !entry.DBDCookieExpiresAt.After(now):
		return "dbd cookie expired. Refreshing..."
	default:
		return "dbd cookie expires soon. Refreshing..."
	}
}

// validateWithSlack calls auth.test with the renewed cookies on a plain client
// that has no renewal of its own.
func validateWithSlack(_ context.Context, token string, credentials slack.SessionCredentials) error {
	result, err := slack.NewClient(token, credentials.Cookie, credentials.DBDCookie).AuthTest()
	if err != nil {
		return fmt.Errorf("auth.test: %w", err)
	}
	if !result.OK {
		return fmt.Errorf("Slack rejected the renewed cookies: %s", result.Error)
	}
	return nil
}

func (p *Provider) acquireRenewalLock(ctx context.Context) (func() error, error) {
	profileDir, err := browser.ProfileDir()
	if err != nil {
		return nil, err
	}
	return filelock.Acquire(ctx, filepath.Join(profileDir, "slackcli-session-renew.lock"))
}

func (p *Provider) propagate(active keychain.Entry, savedAt time.Time) {
	entries, _, err := p.store.List()
	if err != nil {
		slog.Debug("could not list Enterprise entries for renewed DBSC propagation", "err", err)
		return
	}

	grid := make(map[string]struct{}, len(active.GridWorkspaces))
	for _, workspace := range active.GridWorkspaces {
		grid[workspace] = struct{}{}
	}
	for _, entry := range entries {
		if entry.Workspace == active.Workspace || !sameEnterpriseSession(active, entry, grid) {
			continue
		}
		entry.Cookie = active.Cookie
		entry.DBDCookie = active.DBDCookie
		entry.DBDCookieDomain = active.DBDCookieDomain
		entry.DBDCookiePath = active.DBDCookiePath
		entry.DBDCookieExpiresAt = cloneTime(active.DBDCookieExpiresAt)
		entry.SavedAt = savedAt
		if err := p.store.Save(entry); err != nil {
			slog.Debug("could not propagate renewed DBSC cookie to Enterprise workspace", "workspace", entry.Workspace, "err", err)
		}
	}
}

func sameEnterpriseSession(active, candidate keychain.Entry, grid map[string]struct{}) bool {
	if active.EnterpriseID != "" {
		return candidate.EnterpriseID == active.EnterpriseID
	}
	_, ok := grid[candidate.Workspace]
	return ok
}

// superseded reports whether entry holds different cookies from the ones a
// request used, meaning another request or process has renewed them since.
func superseded(entry keychain.Entry, used slack.SessionCredentials) bool {
	return entry.Cookie != used.Cookie || entry.DBDCookie != used.DBDCookie
}

// usable reports whether a saved entry's dbd can be sent without renewing it.
func usable(entry keychain.Entry, now time.Time) bool {
	return entry.DBDCookie != "" && !shouldRenew(entry, now)
}

func shouldRenew(entry keychain.Entry, now time.Time) bool {
	return entry.DBDCookie != "" && entry.DBDCookieExpiresAt != nil && !entry.DBDCookieExpiresAt.After(now.Add(expiryMargin))
}

func sessionCredentials(entry keychain.Entry) slack.SessionCredentials {
	return slack.SessionCredentials{
		Workspace: entry.Workspace,
		Cookie:    entry.Cookie,
		DBDCookie: entry.DBDCookie,
	}
}

func cloneTime(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}

func (p *Provider) withReauthGuidance(err error) error {
	return fmt.Errorf("automatic Slack session renewal for %s failed: %w\nRun: slackcli auth reauth --workspace %s", p.entry.Workspace, err, p.entry.Workspace)
}
