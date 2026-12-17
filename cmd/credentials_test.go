package cmd

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/cgrossde/slackcli/internal/keychain"
)

// fakeResolver builds a credentialResolver over an in-memory Keychain. It
// never touches the real Keychain or Slack.
type fakeResolver struct {
	entries     map[string]keychain.Entry
	def         string
	grid        map[string][]string // Slack's current grid list per saved workspace
	fetchCalls  int
	notices     []string
	defaultSets []string
}

func (f *fakeResolver) resolver() credentialResolver {
	return credentialResolver{
		load: func(ws string) (keychain.Entry, error) {
			entry, ok := f.entries[ws]
			if !ok {
				return keychain.Entry{}, keychain.ErrNotFound
			}
			return entry, nil
		},
		list: func() ([]keychain.Entry, error) {
			out := make([]keychain.Entry, 0, len(f.entries))
			for _, entry := range f.entries {
				out = append(out, entry)
			}
			return out, nil
		},
		save: func(entry keychain.Entry) error {
			f.entries[entry.Workspace] = entry
			return nil
		},
		resolveDefault: func() (string, error) {
			if f.def == "" {
				return "", errors.New("no default")
			}
			return f.def, nil
		},
		setDefault: func(ws string) error {
			f.def = ws
			f.defaultSets = append(f.defaultSets, ws)
			return nil
		},
		fetchGrid: func(_ context.Context, entry keychain.Entry) ([]string, error) {
			f.fetchCalls++
			domains, ok := f.grid[entry.Workspace]
			if !ok {
				return nil, errors.New("userBoot failed")
			}
			return domains, nil
		},
		notify: func(message string) { f.notices = append(f.notices, message) },
	}
}

const org = "sap.enterprise.slack.com"

func TestResolveGridSiblingUsesOrganizationCredentials(t *testing.T) {
	f := &fakeResolver{
		entries: map[string]keychain.Entry{org: {Workspace: org, Token: "xoxc-org", GridWorkspaces: []string{"concur-blue.slack.com"}}},
		def:     "concur-blue.slack.com",
	}
	ws, entry, err := f.resolver().resolve("concur-blue.slack.com")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if ws != "concur-blue.slack.com" || entry.Token != "xoxc-org" {
		t.Fatalf("resolve = %q, %q; want sibling workspace with organization token", ws, entry.Token)
	}
	if f.fetchCalls != 0 || len(f.defaultSets) != 0 {
		t.Fatalf("stored list matched; want no refresh or default change (fetches %d, defaults %v)", f.fetchCalls, f.defaultSets)
	}
}

// Both the org host and a member workspace list the sibling; only the default
// holds a token Slack accepts, so it must win regardless of Keychain order.
func TestResolveGridSiblingPrefersDefaultOwner(t *testing.T) {
	sibling := "sap-ml.slack.com"
	f := &fakeResolver{
		entries: map[string]keychain.Entry{
			org:                     {Workspace: org, Token: "xoxc-dead", GridWorkspaces: []string{sibling}},
			"concur-blue.slack.com": {Workspace: "concur-blue.slack.com", Token: "xoxc-live", GridWorkspaces: []string{sibling}},
		},
		def: "concur-blue.slack.com",
	}
	ws, entry, err := f.resolver().resolve(sibling)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if ws != sibling || entry.Token != "xoxc-live" {
		t.Fatalf("resolve = %q, %q; want %q with the default workspace's token", ws, entry.Token, sibling)
	}
}

func TestResolveRefreshesOutdatedGridList(t *testing.T) {
	f := &fakeResolver{
		entries: map[string]keychain.Entry{org: {Workspace: org, Token: "xoxc-org"}}, // saved before grid lists existed
		def:     "concur-blue.slack.com",
		grid:    map[string][]string{org: {"sap-btp.slack.com", "concur-blue.slack.com"}},
	}
	ws, entry, err := f.resolver().resolve("concur-blue.slack.com")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if ws != "concur-blue.slack.com" || entry.Token != "xoxc-org" {
		t.Fatalf("resolve = %q, %q; want refreshed organization entry", ws, entry.Token)
	}
	if got := f.entries[org].GridWorkspaces; len(got) != 2 {
		t.Fatalf("saved grid list = %v, want refreshed list persisted", got)
	}
	if len(f.defaultSets) != 0 {
		t.Fatalf("default changed to %v; the refreshed list already resolves it", f.defaultSets)
	}
}

func TestResolveRepairsStaleDefaultWithSingleSavedWorkspace(t *testing.T) {
	f := &fakeResolver{
		entries: map[string]keychain.Entry{org: {Workspace: org, Token: "xoxc-org"}},
		def:     "gone.slack.com",
		grid:    map[string][]string{org: {"sap-btp.slack.com"}},
	}
	ws, entry, err := f.resolver().resolve("gone.slack.com")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if ws != org || entry.Token != "xoxc-org" {
		t.Fatalf("resolve = %q, %q; want the only saved workspace", ws, entry.Token)
	}
	if f.def != org {
		t.Fatalf("stored default = %q, want repaired to %q", f.def, org)
	}
	if len(f.notices) != 1 || !strings.Contains(f.notices[0], "making it the default") {
		t.Fatalf("notices = %q, want one notice about the repaired default", f.notices)
	}
}

func TestResolveNeverSwapsExplicitWorkspace(t *testing.T) {
	f := &fakeResolver{
		entries: map[string]keychain.Entry{org: {Workspace: org}},
		def:     org,
	}
	// --workspace other.slack.com: falls back to the default (org-host URL
	// case) but never rewrites the stored default.
	ws, _, err := f.resolver().resolve("other.slack.com")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if ws != org || len(f.defaultSets) != 0 {
		t.Fatalf("resolve = %q, default sets %v; want default used without rewriting it", ws, f.defaultSets)
	}
}

func TestResolveDoesNotGuessBetweenSeveralWorkspaces(t *testing.T) {
	f := &fakeResolver{
		entries: map[string]keychain.Entry{
			org:               {Workspace: org},
			"other.slack.com": {Workspace: "other.slack.com"},
		},
		def: "gone.slack.com",
	}
	_, _, err := f.resolver().resolve("gone.slack.com")
	if err == nil {
		t.Fatal("resolve guessed a workspace among several saved ones")
	}
	if !strings.Contains(err.Error(), "auth default --workspace") || !strings.Contains(err.Error(), org) {
		t.Fatalf("error = %v, want saved workspaces and auth default hint", err)
	}
	if len(f.defaultSets) != 0 {
		t.Fatalf("default changed to %v", f.defaultSets)
	}
}
