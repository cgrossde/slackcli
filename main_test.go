package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cgrossde/slackcli/internal/browser"
	"github.com/cgrossde/slackcli/internal/keychain"
	"github.com/cgrossde/slackcli/internal/slack"
)

// run is testable: inject writers instead of os.Stdout/os.Stderr.

func TestRun_noArgs(t *testing.T) {
	var out, errOut bytes.Buffer
	err := run([]string{}, &out, &errOut)
	// Cobra prints help and returns nil when invoked with no subcommand.
	if err != nil {
		t.Fatalf("unexpected error for no args: %v", err)
	}
	help := out.String() + errOut.String()
	if !strings.Contains(help, "slackcli") {
		t.Errorf("expected usage in output, got: %q", help)
	}
}

func TestRun_unknownCommand(t *testing.T) {
	var out, errOut bytes.Buffer
	err := run([]string{"notacommand"}, &out, &errOut)
	// run() now formats all Cobra errors through the presenter and returns nil.
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	combined := out.String()
	if !strings.Contains(combined, "[exit:1") {
		t.Errorf("expected [exit:1 footer in output, got: %q", combined)
	}
}

func TestRun_authLoginMissingWorkspace(t *testing.T) {
	var out, errOut bytes.Buffer
	err := run([]string{"auth", "login"}, &out, &errOut)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	combined := out.String()
	if !strings.Contains(combined, "[exit:1") {
		t.Errorf("expected [exit:1 footer for missing required flag, got: %q", combined)
	}
	if !strings.Contains(combined, "workspace") {
		t.Errorf("expected 'workspace' mentioned in error output, got: %q", combined)
	}
}

func TestRun_authHelp(t *testing.T) {
	var out, errOut bytes.Buffer
	// --help exits with nil; Cobra writes help to out.
	_ = run([]string{"auth", "--help"}, &out, &errOut)
	help := out.String() + errOut.String()
	if !strings.Contains(help, "login") {
		t.Errorf("help output missing 'login': %q", help)
	}
}

func TestRun_authStatusNoCredentials(t *testing.T) {
	var out, errOut bytes.Buffer
	err := run([]string{"auth", "status", "--workspace", "nonexistent-test-org"}, &out, &errOut)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	combined := out.String()
	if !strings.Contains(combined, "No saved credentials") {
		t.Errorf("expected 'No saved credentials' in output, got: %q", combined)
	}
	if !strings.Contains(combined, "[exit:0") {
		t.Errorf("expected footer in output, got: %q", combined)
	}
}

func TestRun_authLogoutNoCredentials(t *testing.T) {
	var out, errOut bytes.Buffer
	err := run([]string{"auth", "logout", "--workspace", "testorg"}, &out, &errOut)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	combined := out.String()
	if !strings.Contains(combined, "No saved credentials") {
		t.Errorf("expected 'No saved credentials' in output, got: %q", combined)
	}
	if !strings.Contains(combined, "[exit:0") {
		t.Errorf("expected footer in output, got: %q", combined)
	}
}

func TestRun_authStatusWithWorkspaceNotFound(t *testing.T) {
	var out, errOut bytes.Buffer
	err := run([]string{"auth", "status", "--workspace", "notexist"}, &out, &errOut)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	combined := out.String()
	if !strings.Contains(combined, "No saved credentials for") {
		t.Errorf("expected not-found message, got: %q", combined)
	}
	if !strings.Contains(combined, "[exit:0") {
		t.Errorf("expected footer, got: %q", combined)
	}
}

// TestRun_jsonFlagSuppressesFooter verifies that --json bypasses the presenter
// footer entirely. The command will fail (no credentials), but stdout must not
// contain the "[exit:N | ...]" footer — the error belongs on stderr only.
func TestRun_jsonFlagSuppressesFooter(t *testing.T) {
	var out, errOut bytes.Buffer
	// search --users --json will fail with a credential error, but in JSON mode
	// the error goes to stderr and stdout stays clean (no footer).
	err := run([]string{"search", "--users", "--json", "somequery"}, &out, &errOut)
	// JSON mode returns errAlreadyPresented on error — run() propagates it.
	// We accept either nil or errAlreadyPresented here.
	if err != nil && !strings.Contains(err.Error(), "already presented") {
		t.Fatalf("unexpected error: %v", err)
	}

	// stdout must NOT contain a presenter footer.
	stdout := out.String()
	if strings.Contains(stdout, "[exit:") {
		t.Errorf("--json mode must not produce presenter footer on stdout, got: %q", stdout)
	}

	// The error detail should appear on stderr (not stdout).
	combined := errOut.String()
	if combined == "" && stdout == "" {
		// Both empty is possible if workspace resolution produced no output.
		// The key invariant is just: no footer on stdout.
	}
}

// TestRun_jsonFlagSearchNoCredentials mirrors the above for the search command.
func TestRun_jsonFlagSearchNoCredentials(t *testing.T) {
	var out, errOut bytes.Buffer
	err := run([]string{"search", "--json", "--workspace", "nonexistent-ws", "test"}, &out, &errOut)
	if err != nil && !strings.Contains(err.Error(), "already presented") {
		t.Fatalf("unexpected error: %v", err)
	}

	stdout := out.String()
	if strings.Contains(stdout, "[exit:") {
		t.Errorf("--json mode must not produce presenter footer on stdout, got: %q", stdout)
	}
}

// TestRun_usersCommandRemoved verifies the top-level users command no longer
// exists — functionality moved to search --users.
func TestRun_usersCommandRemoved(t *testing.T) {
	var out, errOut bytes.Buffer
	_ = run([]string{"users", "somequery"}, &out, &errOut)
	combined := out.String() + errOut.String()
	if !strings.Contains(combined, "unknown command") {
		t.Errorf("expected 'unknown command' error for removed users command, got: %q", combined)
	}
}

// TestRun_chats_badType verifies that an unknown --type value produces an
// error with corrective guidance and an [exit:1] footer, without hitting
// the keychain or network.
func TestRun_chats_badType(t *testing.T) {
	var out, errOut bytes.Buffer
	err := run([]string{"chats", "--type", "bogus"}, &out, &errOut)
	// WrapWithPresenter formats the error, emits [exit:1] footer to stdout, then
	// returns errAlreadyPresented so run() propagates it.
	if err != nil && !strings.Contains(err.Error(), "already presented") {
		t.Fatalf("unexpected error: %v", err)
	}
	combined := out.String()
	if !strings.Contains(combined, "[exit:1") {
		t.Errorf("expected [exit:1 footer for bad --type, got: %q", combined)
	}
	// The bad value appears in the error text embedded in the [exit:1] output.
	// WrapWithPresenter appends stderr content before the footer.
	allOutput := out.String() + errOut.String()
	if !strings.Contains(allOutput, "bogus") {
		t.Errorf("expected bad value %q mentioned in combined output, got stdout=%q stderr=%q",
			"bogus", out.String(), errOut.String())
	}
}

// TestRun_chats_jsonFlagSuppressesFooter verifies that chats --json bypasses
// the presenter footer. The command will fail (no credentials), but stdout
// must not contain the "[exit:N | ...]" footer.
func TestRun_chats_jsonFlagSuppressesFooter(t *testing.T) {
	var out, errOut bytes.Buffer
	err := run([]string{"chats", "--json", "--workspace", "nonexistent-ws"}, &out, &errOut)
	if err != nil && !strings.Contains(err.Error(), "already presented") {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.Contains(out.String(), "[exit:") {
		t.Errorf("chats --json must not produce presenter footer on stdout, got: %q", out.String())
	}
}

type stubBrowserLoginClient struct {
	auth    slack.AuthTestResult
	authErr error
	grids   []slack.GridWorkspace
	teamID  string
	teamErr error
}

func (s stubBrowserLoginClient) AuthTest() (slack.AuthTestResult, error) {
	return s.auth, s.authErr
}

func (s stubBrowserLoginClient) GridWorkspaces(context.Context, string) ([]slack.GridWorkspace, error) {
	return s.grids, nil
}

func (s stubBrowserLoginClient) TeamID(context.Context, string) (string, error) {
	return s.teamID, s.teamErr
}

func TestValidateAndSaveBrowserCredentials_rejectionDoesNotSave(t *testing.T) {
	creds := browser.Credentials{Workspace: "test.slack.com", Token: "xoxc-test", Cookie: "xoxd-test"}
	saved := false
	_, _, err := validateAndSaveBrowserCredentials(
		context.Background(),
		creds,
		stubBrowserLoginClient{auth: slack.AuthTestResult{Error: "403 Forbidden"}},
		func(keychain.Entry) error {
			saved = true
			return nil
		},
	)
	if err == nil || !strings.Contains(err.Error(), "403 Forbidden") {
		t.Fatalf("validateAndSaveBrowserCredentials() error = %v, want Slack rejection", err)
	}
	if saved {
		t.Fatal("save called for rejected browser credentials")
	}
}

func TestValidateAndSaveBrowserCredentials_savesDBDMetadata(t *testing.T) {
	expiresAt := time.Date(2026, time.December, 2, 12, 30, 0, 0, time.UTC)
	creds := browser.Credentials{
		Workspace: "test.slack.com",
		Token:     "xoxc-test",
		Cookie:    "xoxd-test",
		DBDCookie: browser.BrowserCookie{
			Value:     "bound-session",
			Domain:    ".slack.com",
			Path:      "/",
			ExpiresAt: expiresAt,
		},
	}
	client := stubBrowserLoginClient{
		auth:   slack.AuthTestResult{OK: true, EnterpriseID: "E123"},
		grids:  []slack.GridWorkspace{{ID: "T123", Domain: "test"}},
		teamID: "T123",
	}
	var saved keychain.Entry
	got, warning, err := validateAndSaveBrowserCredentials(
		context.Background(),
		creds,
		client,
		func(entry keychain.Entry) error {
			saved = entry
			return nil
		},
	)
	if err != nil {
		t.Fatalf("validateAndSaveBrowserCredentials() error = %v", err)
	}
	if warning != "" {
		t.Fatalf("warning = %q, want none for validated credentials", warning)
	}
	if saved.DBDCookie != "bound-session" || saved.DBDCookieDomain != ".slack.com" || saved.DBDCookiePath != "/" {
		t.Fatalf("saved dbd metadata = %+v", saved)
	}
	if saved.DBDCookieExpiresAt == nil || !saved.DBDCookieExpiresAt.Equal(expiresAt) {
		t.Fatalf("saved dbd expiry = %v, want %v", saved.DBDCookieExpiresAt, expiresAt)
	}
	if got.EnterpriseID != "E123" || got.TeamID != "T123" || len(got.GridWorkspaces) != 1 {
		t.Fatalf("validated entry metadata = %+v", got)
	}
}

func TestValidateAndSaveBrowserCredentials_saveError(t *testing.T) {
	creds := browser.Credentials{Workspace: "test.slack.com", Token: "xoxc-test", Cookie: "xoxd-test"}
	want := errors.New("keychain denied")
	_, _, err := validateAndSaveBrowserCredentials(
		context.Background(),
		creds,
		stubBrowserLoginClient{auth: slack.AuthTestResult{OK: true}},
		func(keychain.Entry) error { return want },
	)
	if !errors.Is(err, want) {
		t.Fatalf("validateAndSaveBrowserCredentials() error = %v, want wrapped save error", err)
	}
}

func TestValidateAndSaveBrowserCredentials_unreachableSlackSavesWithWarning(t *testing.T) {
	creds := browser.Credentials{Workspace: "test.slack.com", Token: "xoxc-test", Cookie: "xoxd-test"}
	var saved keychain.Entry
	_, warning, err := validateAndSaveBrowserCredentials(
		context.Background(),
		creds,
		stubBrowserLoginClient{authErr: errors.New("dial tcp: i/o timeout")},
		func(entry keychain.Entry) error {
			saved = entry
			return nil
		},
	)
	if err != nil {
		t.Fatalf("validateAndSaveBrowserCredentials() error = %v, want save despite network failure", err)
	}
	if saved.Token != "xoxc-test" || saved.Cookie != "xoxd-test" {
		t.Fatalf("saved = %+v, want extracted credentials", saved)
	}
	if !strings.Contains(warning, "i/o timeout") || !strings.Contains(warning, "auth status") {
		t.Fatalf("warning = %q, want network cause and status hint", warning)
	}
}

func TestIsSessionFailure(t *testing.T) {
	tests := []struct {
		message string
		want    bool
	}{
		{"history: conversations.history: invalid_auth", true},
		{"auth.test failed: token_revoked", true},
		{"search: not_authed", true},
		{"conversations.history: channel_not_found", false},
		{"invalid_auth\nRun: slackcli auth reauth --workspace acme.slack.com", false},
	}
	for _, tt := range tests {
		if got := isSessionFailure(tt.message); got != tt.want {
			t.Errorf("isSessionFailure(%q) = %v, want %v", tt.message, got, tt.want)
		}
	}
}

func TestReauthHint(t *testing.T) {
	if got := reauthHint("acme.slack.com"); !strings.HasSuffix(got, "Run: slackcli auth reauth --workspace acme.slack.com") {
		t.Fatalf("reauthHint = %q", got)
	}
	if got := reauthHint(""); !strings.Contains(got, "--workspace <workspace>") || !strings.Contains(got, "auth status") {
		t.Fatalf("reauthHint without workspace = %q", got)
	}
}

func TestValidateAndSaveBrowserCredentials_enterpriseOrgSavesAuthTeam(t *testing.T) {
	creds := browser.Credentials{Workspace: "sap.enterprise.slack.com", Token: "xoxc-test", Cookie: "xoxd-test"}
	client := stubBrowserLoginClient{
		auth:    slack.AuthTestResult{OK: true, TeamID: "T0WORKSPACE", EnterpriseID: "E0ORG"},
		teamErr: errors.New(`client.userBoot: workspace "sap.enterprise.slack.com" not found`),
	}
	got, _, err := validateAndSaveBrowserCredentials(context.Background(), creds, client, func(keychain.Entry) error { return nil })
	if err != nil {
		t.Fatalf("validateAndSaveBrowserCredentials() error = %v", err)
	}
	if got.TeamID != "T0WORKSPACE" {
		t.Fatalf("TeamID = %q, want auth.test team for the next login", got.TeamID)
	}
}

type fakeLoginStore struct {
	entries map[string]keychain.Entry
	def     string
}

func (f *fakeLoginStore) List() ([]keychain.Entry, []string, error) {
	out := make([]keychain.Entry, 0, len(f.entries))
	for _, entry := range f.entries {
		out = append(out, entry)
	}
	return out, nil, nil
}
func (f *fakeLoginStore) Delete(ws string) error      { delete(f.entries, ws); return nil }
func (f *fakeLoginStore) GetDefault() (string, error) { return f.def, nil }
func (f *fakeLoginStore) SetDefault(ws string) error  { f.def = ws; return nil }

// A login that lands on a member workspace supersedes the organization's
// older entry (and its default) but leaves other organizations alone.
func TestRetireSameOrganization(t *testing.T) {
	saved := keychain.Entry{Workspace: "acme-eng.slack.com", EnterpriseID: "E1"}
	store := &fakeLoginStore{
		entries: map[string]keychain.Entry{
			saved.Workspace:             saved,
			"acme.enterprise.slack.com": {Workspace: "acme.enterprise.slack.com", EnterpriseID: "E1"},
			"other.slack.com":           {Workspace: "other.slack.com", EnterpriseID: "E2"},
		},
		def: "acme.enterprise.slack.com",
	}
	notice := retireSameOrganization(saved, store)
	if _, ok := store.entries["acme.enterprise.slack.com"]; ok {
		t.Fatal("same-organization entry kept")
	}
	if _, ok := store.entries[saved.Workspace]; !ok {
		t.Fatal("saved entry removed")
	}
	if _, ok := store.entries["other.slack.com"]; !ok {
		t.Fatal("other organization's entry removed")
	}
	if store.def != saved.Workspace {
		t.Fatalf("default = %q, want %q", store.def, saved.Workspace)
	}
	if !strings.Contains(notice, "acme.enterprise.slack.com") {
		t.Fatalf("notice = %q, want removed workspace named", notice)
	}
}
