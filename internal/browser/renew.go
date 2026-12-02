package browser

import (
	"context"
	"fmt"
	"os/exec"
	"time"
)

const renewalPollInterval = 250 * time.Millisecond

// RenewedSession contains the domain-wide Slack cookies refreshed by Chromium.
type RenewedSession struct {
	Cookie    string
	DBDCookie BrowserCookie
}

// RenewDBD launches unified headless Chromium with slackcli's persistent
// profile, drops the profile's dbd and reloads the workspace so Chrome performs
// DBSC renewal, and returns the resulting d and dbd cookies. A profile dbd that
// already differs from previous is returned without renewal. It does not read
// localStorage or require an interactive login flow.
func RenewDBD(ctx context.Context, workspace string, previous BrowserCookie, timeout time.Duration) (RenewedSession, error) {
	if timeout <= 0 {
		timeout = 20 * time.Second
	}

	workspaceURL, err := normalizeWorkspaceURL(workspace)
	if err != nil {
		return RenewedSession{}, fmt.Errorf("invalid workspace: %w", err)
	}
	binary, err := FindChromiumBinary()
	if err != nil {
		return RenewedSession{}, err
	}
	profileDir, err := chromiumProfileDir()
	if err != nil {
		return RenewedSession{}, fmt.Errorf("cannot determine Chromium browser profile directory: %w", err)
	}
	release, err := acquireProfileLock(ctx, profileDir)
	if err != nil {
		return RenewedSession{}, err
	}
	defer release()

	var browserCmd *exec.Cmd
	if !cdpReachable(cdpPort) {
		browserCmd, err = launchChromium(binary, profileDir, workspaceURL, cdpPort, true)
		if err != nil {
			return RenewedSession{}, fmt.Errorf("failed to launch headless Chromium: %w", err)
		}
		defer stopLaunchedChromium(browserCmd, cdpPort)
	}
	if err := waitForCDP(ctx, cdpPort, cdpStartupTimeout); err != nil {
		return RenewedSession{}, fmt.Errorf("Chromium browser CDP not available: %w", err)
	}

	targetID, wsURL, err := cdpFindOrOpenPage(cdpPort, workspaceURL)
	if err != nil {
		return RenewedSession{}, err
	}
	defer cdpCloseTab(cdpPort, targetID)

	conn, err := cdpConnect(wsURL)
	if err != nil {
		return RenewedSession{}, fmt.Errorf("cannot connect to Chromium DevTools: %w", err)
	}
	defer conn.Close()
	if _, err := conn.Send("Network.enable", nil); err != nil {
		return RenewedSession{}, fmt.Errorf("Network.enable failed: %w", err)
	}
	readCookies := func() (string, BrowserCookie, error) {
		rawCookies, err := conn.Send("Network.getCookies", map[string]any{
			"urls": []string{"https://slack.com", workspaceURL},
		})
		if err != nil {
			return "", BrowserCookie{}, fmt.Errorf("read renewed Slack cookies: %w", err)
		}
		d, dbd := parseSlackCookies(rawCookies)
		return d, dbd, nil
	}

	d, dbd, err := readCookies()
	if err != nil {
		return RenewedSession{}, err
	}
	if d != "" && dbd.Value != "" && cookieRenewed(previous, dbd) {
		return RenewedSession{Cookie: d, DBDCookie: dbd}, nil
	}
	// Chromium refreshes a DBSC session only when a request lacks the bound
	// cookie; while dbd is unexpired a reload just sends it again.
	if dbd.Value != "" {
		if _, err := conn.Send("Network.deleteCookies", map[string]any{
			"name": "dbd", "domain": dbd.Domain, "path": dbd.Path,
		}); err != nil {
			return RenewedSession{}, fmt.Errorf("drop expiring dbd cookie: %w", err)
		}
	}
	if _, err := conn.Send("Page.reload", map[string]any{"ignoreCache": true}); err != nil {
		return RenewedSession{}, fmt.Errorf("reload Slack workspace: %w", err)
	}

	timeoutCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		d, dbd, err := readCookies()
		if err != nil {
			return RenewedSession{}, err
		}
		if d != "" && dbd.Value != "" && cookieRenewed(previous, dbd) {
			return RenewedSession{Cookie: d, DBDCookie: dbd}, nil
		}

		select {
		case <-timeoutCtx.Done():
			if ctx.Err() != nil {
				return RenewedSession{}, ctx.Err()
			}
			return RenewedSession{}, fmt.Errorf("DBSC cookie renewal timed out after %s", timeout)
		case <-time.After(renewalPollInterval):
		}
	}
}

func cookieRenewed(previous, current BrowserCookie) bool {
	if previous.Value == "" {
		return true
	}
	if current.Value != previous.Value {
		return true
	}
	return !current.ExpiresAt.IsZero() && current.ExpiresAt.After(previous.ExpiresAt)
}
