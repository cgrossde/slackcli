package cmd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/cgrossde/slackcli/internal/keychain"
	"github.com/cgrossde/slackcli/internal/session"
)

// gridRefreshTimeout bounds the one-time refresh of saved Enterprise Grid
// workspace lists when a workspace cannot be matched to saved credentials.
const gridRefreshTimeout = 30 * time.Second

// credentialResolver finds the saved credentials for a workspace. Its
// dependencies are fields so tests never touch the real Keychain or Slack.
type credentialResolver struct {
	load           func(string) (keychain.Entry, error)
	list           func() ([]keychain.Entry, error)
	save           func(keychain.Entry) error
	resolveDefault func() (string, error)
	setDefault     func(string) error
	// fetchGrid returns the workspace domains of entry's Enterprise Grid
	// organization, e.g. "acme-eng.slack.com".
	fetchGrid func(context.Context, keychain.Entry) ([]string, error)
	notify    func(string)
}

func newCredentialResolver() credentialResolver {
	return credentialResolver{
		load: keychain.Load,
		list: func() ([]keychain.Entry, error) {
			entries, _, err := keychain.List()
			return entries, err
		},
		save:           keychain.Save,
		resolveDefault: keychain.ResolveDefault,
		setDefault:     keychain.SetDefault,
		fetchGrid:      fetchGridDomains,
		notify:         session.Notify,
	}
}

func fetchGridDomains(ctx context.Context, entry keychain.Entry) ([]string, error) {
	grids, err := newSessionClient(entry).GridWorkspaces(ctx, entry.Workspace)
	if err != nil {
		return nil, err
	}
	domains := make([]string, len(grids))
	for i, grid := range grids {
		domains[i] = grid.Domain + ".slack.com"
	}
	return domains, nil
}

// loadCredentials resolves the keychain entry for workspace and returns the
// domain the caller should talk to.
//
//  1. The entry saved under workspace itself.
//  2. Enterprise Grid sibling: the saved entry whose grid_workspaces lists
//     workspace. One browser session covers the whole organization, so the
//     requested workspace is kept for API calls and only the credentials are
//     borrowed.
//  3. Repair an outdated list: refresh every saved entry's grid_workspaces
//     from Slack, save it, and retry step 2.
//  4. The stored default, resolved the same way. This covers URLs that carry
//     the org-level host ("acme.enterprise.slack.com") when the credentials
//     were saved under a member workspace.
//  5. Repair a stale default: when the stored default itself has no
//     credentials and exactly one workspace is saved, use that one and make
//     it the default. Never done for a workspace passed explicitly.
func loadCredentials(workspace string) (string, keychain.Entry, error) {
	return newCredentialResolver().resolve(workspace)
}

func (r credentialResolver) resolve(workspace string) (string, keychain.Entry, error) {
	entry, err := r.loadOrGridOwner(workspace)
	if err == nil {
		return workspace, entry, nil
	}
	if !errors.Is(err, keychain.ErrNotFound) {
		return "", keychain.Entry{}, fmt.Errorf(
			"no credentials for workspace %q (run: slackcli auth login --workspace %s): %w",
			workspace, workspace, err,
		)
	}

	entries, listErr := r.list()
	if listErr != nil {
		return "", keychain.Entry{}, fmt.Errorf("listing saved workspaces: %w", listErr)
	}
	if entry, ok := r.refreshGridOwner(entries, workspace); ok {
		return workspace, entry, nil
	}

	def, defErr := r.resolveDefault()
	if defErr == nil && def != workspace {
		if entry, err := r.loadOrGridOwner(def); err == nil {
			return def, entry, nil
		}
	}
	if defErr == nil && def == workspace && len(entries) == 1 {
		only := entries[0]
		if err := r.setDefault(only.Workspace); err != nil {
			slog.Debug("could not repair the stored default workspace", "err", err)
		}
		r.notify(fmt.Sprintf(
			"Default workspace %q has no saved credentials; using %q and making it the default.",
			workspace, only.Workspace,
		))
		return only.Workspace, only, nil
	}
	return "", keychain.Entry{}, missingCredentialsError(workspace, entries)
}

// loadOrGridOwner loads the entry saved for workspace, or else the entry of
// the Enterprise Grid organization whose stored list names it.
func (r credentialResolver) loadOrGridOwner(workspace string) (keychain.Entry, error) {
	entry, err := r.load(workspace)
	if err == nil || !errors.Is(err, keychain.ErrNotFound) {
		return entry, err
	}
	entries, err := r.list()
	if err != nil {
		return keychain.Entry{}, fmt.Errorf("listing saved workspaces: %w", err)
	}
	def, _ := r.resolveDefault()
	if owner, ok := gridOwnerOf(entries, workspace, def); ok {
		return owner, nil
	}
	return keychain.Entry{}, keychain.ErrNotFound
}

// refreshGridOwner re-fetches grid_workspaces for every saved entry, saves
// lists that changed, and returns the entry that now lists workspace.
func (r credentialResolver) refreshGridOwner(entries []keychain.Entry, workspace string) (keychain.Entry, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), gridRefreshTimeout)
	defer cancel()
	for _, entry := range entries {
		domains, err := r.fetchGrid(ctx, entry)
		if err != nil {
			slog.Debug("could not refresh Enterprise Grid workspaces", "workspace", entry.Workspace, "err", err)
			continue
		}
		if sameDomains(entry.GridWorkspaces, domains) {
			continue
		}
		// Reload first: a DBSC renewal during the fetch may have saved newer cookies.
		latest, err := r.load(entry.Workspace)
		if err != nil {
			latest = entry
		}
		latest.GridWorkspaces = domains
		if err := r.save(latest); err != nil {
			slog.Debug("could not save refreshed Enterprise Grid workspaces", "workspace", entry.Workspace, "err", err)
		}
		if _, ok := gridOwnerOf([]keychain.Entry{latest}, workspace, ""); ok {
			return latest, true
		}
	}
	return keychain.Entry{}, false
}

// gridOwnerOf returns the saved entry whose grid list names workspace. Several
// entries of one organization (e.g. the org host and a member workspace) can
// list it, and one of them may hold a token Slack no longer accepts; the
// entry saved under preferred (the default workspace) wins so the order of
// the Keychain index never decides which token is used.
func gridOwnerOf(entries []keychain.Entry, workspace, preferred string) (keychain.Entry, bool) {
	workspace = strings.TrimSuffix(workspace, ".")
	var owner keychain.Entry
	found := false
	for _, entry := range entries {
		if !slices.ContainsFunc(entry.GridWorkspaces, func(s string) bool { return strings.EqualFold(s, workspace) }) {
			continue
		}
		if strings.EqualFold(entry.Workspace, preferred) {
			return entry, true
		}
		if !found {
			owner, found = entry, true
		}
	}
	return owner, found
}

func sameDomains(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !strings.EqualFold(a[i], b[i]) {
			return false
		}
	}
	return true
}

func missingCredentialsError(workspace string, entries []keychain.Entry) error {
	if len(entries) == 0 {
		return fmt.Errorf(
			"no credentials for workspace %q\nRun: slackcli auth login --workspace %s",
			workspace, workspace,
		)
	}
	saved := make([]string, len(entries))
	for i, entry := range entries {
		saved[i] = entry.Workspace
	}
	return fmt.Errorf(
		"no credentials for workspace %q, and no saved Enterprise Grid organization lists it (saved: %s)\n"+
			"Run: slackcli auth default --workspace %s   (use saved credentials by default)\n"+
			"  or: slackcli auth login --workspace %s",
		workspace, strings.Join(saved, ", "), saved[0], workspace,
	)
}
