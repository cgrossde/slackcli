// Package browser extracts Slack session credentials (xoxc token + xoxd cookie)
// using the Chrome DevTools Protocol (CDP). No third-party browser automation
// dependencies — CDP is spoken over a hand-rolled RFC 6455 WebSocket client.
//
// Flow:
//  1. Find a Chromium-based browser binary.
//  2. Launch it with --remote-debugging-port (reuse if already running).
//  3. Find or open a tab navigated to the workspace URL.
//  4. Poll Network.getCookies for the "d" cookie and Runtime.evaluate for the
//     xoxc token in localStorage until both are found or timeout elapses.
package browser

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	cdpPort                = 9235
	cdpStartupTimeout      = 15 * time.Second
	browserShutdownTimeout = 5 * time.Second
	defaultTimeout         = 5 * time.Minute
	pollInterval           = 2 * time.Second
)

// tokenRE matches a valid Slack client (xoxc) token.
var tokenRE = regexp.MustCompile(`xoxc-[0-9]+-[0-9]+-[0-9]+-[0-9a-z]+`)

// ErrBrowserClosed is returned when the browser is closed before authentication completes.
var ErrBrowserClosed = errors.New("browser was closed before authentication completed")

// BrowserCookie is a cookie captured from Chromium with the metadata needed
// to replay it outside the browser and decide when it needs renewal.
type BrowserCookie struct {
	Value     string
	Domain    string
	Path      string
	ExpiresAt time.Time
}

// Credentials holds the Slack browser-session credentials.
type Credentials struct {
	Token     string
	Cookie    string
	DBDCookie BrowserCookie
	Workspace string
}

// Options configures browser extraction.
type Options struct {
	// Timeout is the maximum time to wait for Slack to become authenticated.
	// Defaults to 5 minutes.
	Timeout time.Duration
	// Headless runs full Chromium without displaying a window. The persistent
	// profile is still used, including its DBSC session and signing key.
	Headless bool
	// TeamID is the workspace (T…) used at the previous login, if known. On an
	// Enterprise organization URL, login opens it directly instead of stopping
	// at the Workspace Directory.
	TeamID string
}

// WorkspaceHost returns the canonical host for a workspace argument, such as
// "acme.enterprise.slack.com" for "acme.enterprise" or a full URL.
func WorkspaceHost(workspace string) (string, error) {
	workspaceURL, err := normalizeWorkspaceURL(workspace)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(workspaceURL)
	if err != nil {
		return "", err
	}
	return u.Host, nil
}

// Extract opens Chromium, navigates to the given Slack workspace, waits for
// authentication, and returns the current browser-session credentials.
func Extract(ctx context.Context, workspace string, opts Options) (Credentials, error) {
	if opts.Timeout == 0 {
		opts.Timeout = defaultTimeout
	}

	workspaceURL, err := normalizeWorkspaceURL(workspace)
	if err != nil {
		return Credentials{}, fmt.Errorf("invalid workspace: %w", err)
	}

	binary, err := FindChromiumBinary()
	if err != nil {
		return Credentials{}, err
	}

	profileDir, err := chromiumProfileDir()
	if err != nil {
		return Credentials{}, fmt.Errorf("cannot determine Chromium browser profile directory: %w", err)
	}
	releaseProfile, err := acquireProfileLock(ctx, profileDir)
	if err != nil {
		return Credentials{}, err
	}
	defer releaseProfile()

	// An interrupted renewal can leave headless Chromium on the CDP port. An
	// interactive login attached to it would never show a window, so close it
	// first. Holding the profile lock means no other slackcli is using it.
	if !opts.Headless && cdpReachable(cdpPort) && cdpBrowserIsHeadless(cdpPort) {
		if err := closeOrphanedHeadless(ctx, cdpPort); err != nil {
			return Credentials{}, err
		}
	}

	var browserCmd *exec.Cmd
	if !cdpReachable(cdpPort) {
		browserCmd, err = launchChromium(binary, profileDir, workspaceURL, cdpPort, opts.Headless)
		if err != nil {
			return Credentials{}, fmt.Errorf("failed to launch Chromium browser: %w", err)
		}
		defer stopLaunchedChromium(browserCmd, cdpPort)
	} else {
		slog.Debug("Chromium browser already running, reusing", "port", cdpPort)
	}

	if werr := waitForCDP(ctx, cdpPort, cdpStartupTimeout); werr != nil {
		return Credentials{}, fmt.Errorf("Chromium browser CDP not available: %w", werr)
	}

	targetID, wsURL, nerr := cdpFindOrOpenPage(cdpPort, workspaceURL)
	if nerr != nil {
		return Credentials{}, nerr
	}

	creds, cerr := cdpExtractCredentials(ctx, cdpPort, wsURL, workspaceURL, opts.TeamID, opts.Timeout)

	cdpCloseTab(cdpPort, targetID)

	return creds, cerr
}

// cdpExtractCredentials connects to the CDP WebSocket and polls until the
// xoxc token and d cookie are available. dbd is captured when the session uses DBSC.
//
// The token is read from every open Slack tab, not only the watched one,
// because opening a workspace from the Enterprise Workspace Directory starts
// a new tab. When the watched tab stays on an Enterprise organization's
// directory — signed in, but with no workspace open, so no token —
// workspacePicker opens a workspace, preferring the one used before (teamID).
func cdpExtractCredentials(ctx context.Context, port int, wsURL, workspaceURL, teamID string, timeout time.Duration) (Credentials, error) {
	conn, err := cdpConnect(wsURL)
	if err != nil {
		return Credentials{}, fmt.Errorf("cannot connect to Chromium DevTools: %w", err)
	}
	defer conn.Close()

	if _, err = conn.Send("Network.enable", nil); err != nil {
		return Credentials{}, fmt.Errorf("Network.enable failed: %w", err)
	}

	deadline := time.Now().Add(timeout)
	timeoutCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()

	picker := newWorkspacePicker(workspaceURL, teamID)

	for {
		select {
		case <-timeoutCtx.Done():
			if ctx.Err() != nil {
				return Credentials{}, ctx.Err()
			}
			return Credentials{}, fmt.Errorf("authentication timed out after %s", timeout)
		case <-time.After(pollInterval):
		}

		// Poll current tab URL via Runtime.evaluate so we know where we are.
		currentURL := cdpEvaluateString(conn, "location.href")
		slog.Debug("cdp poll", "url", currentURL)

		// Try to read xoxc from localStorage, in this tab first, then in any
		// other Slack tab, such as a workspace opened from the directory.
		token := cdpReadLocalStorage(conn)
		if token == "" {
			token = cdpReadTokenFromOtherTabs(port, wsURL)
		}

		// Poll for Slack session cookies. A DBSC-protected Chrome session adds
		// the short-lived dbd cookie alongside the long-lived d cookie.
		cookieRaw, cerr := conn.Send("Network.getCookies", map[string]any{
			"urls": []string{"https://slack.com", workspaceURL},
		})
		if cerr != nil {
			return Credentials{}, fmt.Errorf("Chromium browser connection lost (browser was closed?): %w", cerr)
		}
		xoxd, dbd := parseSlackCookies(cookieRaw)

		slog.Debug("cdp poll result", "token_found", token != "", "cookie_found", xoxd != "", "dbd_found", dbd.Value != "")

		// Signed in, but no workspace is open, so there is no token yet.
		if token == "" && xoxd != "" {
			switch action := picker.next(currentURL); action.kind {
			case pickerNavigate:
				slog.Info("opening a Slack workspace to complete login", "url", action.url)
				if _, err := conn.Send("Page.navigate", map[string]any{"url": action.url}); err != nil {
					slog.Debug("navigation failed", "url", action.url, "err", err)
				}
			case pickerOpenFromDirectory:
				cdpOpenDirectoryWorkspace(conn, picker.orgHost)
			}
		}

		if token != "" && xoxd != "" {
			workspaceDomain := workspaceURL
			if u, uErr := url.Parse(workspaceURL); uErr == nil && u.Host != "" {
				workspaceDomain = u.Host
			}
			return Credentials{Token: token, Cookie: xoxd, DBDCookie: dbd, Workspace: workspaceDomain}, nil
		}
	}
}

func cdpEvaluateString(conn *cdpConn, expression string) string {
	raw, err := conn.Send("Runtime.evaluate", map[string]any{
		"expression":    expression,
		"returnByValue": true,
	})
	if err != nil {
		return ""
	}
	var result struct {
		Result struct{ Value string }
	}
	if json.Unmarshal(raw, &result) != nil {
		return ""
	}
	return result.Result.Value
}

func onHost(rawURL, host string) bool {
	u, err := url.Parse(rawURL)
	return err == nil && host != "" && strings.EqualFold(u.Host, host)
}

// cdpReadTokenFromOtherTabs reads the xoxc token from every Slack page target
// except the one at skipWS.
func cdpReadTokenFromOtherTabs(port int, skipWS string) string {
	targets, err := cdpListTargets(port)
	if err != nil {
		return ""
	}
	for _, t := range targets {
		if t.Type != "page" || t.WS == "" || t.WS == skipWS || !isSlackPageURL(t.URL) {
			continue
		}
		conn, err := cdpConnect(t.WS)
		if err != nil {
			continue
		}
		token := cdpReadLocalStorage(conn)
		conn.Close()
		if token != "" {
			slog.Debug("xoxc token found in another Slack tab", "url", t.URL)
			return token
		}
	}
	return ""
}

func cdpListTargets(port int) ([]cdpTarget, error) {
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/json/list", port)) //nolint:noctx
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var targets []cdpTarget
	if err := json.NewDecoder(resp.Body).Decode(&targets); err != nil {
		return nil, err
	}
	return targets, nil
}

func isSlackPageURL(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "slack.com" || strings.HasSuffix(host, ".slack.com")
}

// directoryLinksJS collects every link on the page so the Go side can choose
// a workspace to open.
const directoryLinksJS = `JSON.stringify([...document.querySelectorAll('a[href]')].map(a => a.href))`

// cdpOpenDirectoryWorkspace opens one workspace listed on an Enterprise
// Workspace Directory. It navigates the watched tab to the first workspace
// link; when the page has no usable link it clicks the first "Launch" button,
// whose new tab cdpReadTokenFromOtherTabs then watches. It reports whether it
// opened anything.
func cdpOpenDirectoryWorkspace(conn *cdpConn, orgHost string) bool {
	var hrefs []string
	if raw := cdpEvaluateString(conn, directoryLinksJS); raw != "" {
		_ = json.Unmarshal([]byte(raw), &hrefs)
	}
	if target := pickWorkspaceLaunchURL(hrefs, orgHost); target != "" {
		slog.Info("opening a workspace from the Enterprise Workspace Directory", "url", target)
		if _, err := conn.Send("Page.navigate", map[string]any{"url": target}); err == nil {
			return true
		}
	}
	clicked := cdpEvaluateString(conn, `(() => {
		const el = [...document.querySelectorAll('button, a, [role="button"]')]
			.find(e => /launch in slack/i.test(e.textContent || ''));
		if (!el) return '';
		el.click();
		return 'clicked';
	})()`)
	if clicked != "" {
		slog.Info("opened a workspace from the Enterprise Workspace Directory via its Launch button")
		return true
	}
	slog.Debug("no workspace link found on the Enterprise Workspace Directory")
	return false
}

// pickWorkspaceLaunchURL chooses the first link that opens a workspace in the
// Slack web client: an app.slack.com/client/<team> link, or a link to another
// workspace host under the same Enterprise organization (only for hosts such
// as acme.enterprise.slack.com, never plain *.slack.com, where siblings like
// status.slack.com are not workspaces). orgHost is the directory's own host.
func pickWorkspaceLaunchURL(hrefs []string, orgHost string) string {
	orgHost = strings.ToLower(orgHost)
	orgSuffix := ""
	if i := strings.Index(orgHost, "."); i >= 0 {
		orgSuffix = orgHost[i:] // e.g. ".enterprise.slack.com"
	}
	var sibling string
	for _, href := range hrefs {
		u, err := url.Parse(href)
		if err != nil || u.Scheme != "https" {
			continue
		}
		host := strings.ToLower(u.Hostname())
		if host == "app.slack.com" && strings.HasPrefix(u.Path, "/client/") && len(u.Path) > len("/client/") {
			return href
		}
		if sibling == "" && orgSuffix != ".slack.com" && orgSuffix != "" && host != orgHost && strings.HasSuffix(host, orgSuffix) &&
			strings.Count(host, ".") == strings.Count(orgHost, ".") {
			sibling = href
		}
	}
	return sibling
}

// cdpReadLocalStorage reads the xoxc token from Slack's localStorage via CDP Runtime.evaluate.
func cdpReadLocalStorage(conn *cdpConn) string {
	raw, err := conn.Send("Runtime.evaluate", map[string]any{
		"expression": `(() => {
			try {
				const raw = localStorage.getItem('localConfig_v2');
				if (!raw) return '';
				const cfg = JSON.parse(raw);
				if (!cfg || !cfg.teams) return '';
				for (const id of Object.keys(cfg.teams)) {
					const tok = cfg.teams[id].token;
					if (tok && tok.startsWith('xoxc-')) return tok;
				}
				return '';
			} catch(e) { return ''; }
		})()`,
		"returnByValue": true,
	})
	if err != nil {
		return ""
	}
	var result struct {
		Result struct{ Value string }
	}
	if json.Unmarshal(raw, &result) != nil {
		return ""
	}
	tok := result.Result.Value
	if tok == "" {
		return ""
	}
	if slog.Default().Enabled(context.Background(), slog.LevelDebug) {
		preview := tok
		if len(preview) > 5 {
			preview = preview[:5] + "..."
		}
		slog.Debug("localStorage token", "prefix", preview, "len", len(tok), "matches_re", tokenRE.MatchString(tok))
	}
	if !tokenRE.MatchString(tok) {
		return ""
	}
	return tok
}

// parseSlackCookies extracts d and the optional DBSC-bound dbd cookie from a
// Network.getCookies result. Cookie values are never logged.
func parseSlackCookies(result json.RawMessage) (string, BrowserCookie) {
	var r struct {
		Cookies []struct {
			Name    string  `json:"name"`
			Value   string  `json:"value"`
			Domain  string  `json:"domain"`
			Path    string  `json:"path"`
			Expires float64 `json:"expires"`
		} `json:"cookies"`
	}
	if json.Unmarshal(result, &r) != nil {
		return "", BrowserCookie{}
	}

	var d string
	var dbd BrowserCookie
	for _, c := range r.Cookies {
		if !strings.Contains(c.Domain, "slack.com") {
			continue
		}
		switch c.Name {
		case "d":
			d = c.Value
		case "dbd":
			dbd = BrowserCookie{Value: c.Value, Domain: c.Domain, Path: c.Path}
			if c.Expires > 0 {
				seconds, fraction := math.Modf(c.Expires)
				dbd.ExpiresAt = time.Unix(int64(seconds), int64(fraction*float64(time.Second))).UTC()
			}
		}
	}
	return d, dbd
}

// ── Chromium browser launching ────────────────────────────────────────────────

// FindChromiumBinary returns the path to the first Chromium-based browser
// binary found on the system. SLACKCLI_BROWSER overrides the search;
// CHROME_APP is retained as a backwards-compatible alias.
func FindChromiumBinary() (string, error) {
	if override := os.Getenv("SLACKCLI_BROWSER"); override != "" {
		binary, err := resolveBrowserExecutable(override)
		if err != nil {
			return "", fmt.Errorf("SLACKCLI_BROWSER=%q not found", override)
		}
		return binary, nil
	}
	if override := os.Getenv("CHROME_APP"); override != "" {
		binary, err := resolveBrowserExecutable(override)
		if err != nil {
			return "", fmt.Errorf("CHROME_APP=%q not found", override)
		}
		return binary, nil
	}

	for _, candidate := range chromiumCandidates(runtime.GOOS) {
		if binary, ok := existingExecutable(candidate); ok {
			return binary, nil
		}
	}
	return "", fmt.Errorf("no Chromium-based browser found; set SLACKCLI_BROWSER or CHROME_APP to override")
}

// FindChromeBinary is kept for callers that used the old exported name.
// Deprecated: use FindChromiumBinary.
func FindChromeBinary() (string, error) {
	return FindChromiumBinary()
}

// chromiumCandidates returns known Chromium-based browser locations and
// executable names in preference order. Executable-name entries are resolved
// through PATH, which also supports package-manager installations.
func chromiumCandidates(goos string) []string {
	switch goos {
	case "darwin":
		return []string{
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Google Chrome Beta.app/Contents/MacOS/Google Chrome Beta",
			"/Applications/Google Chrome Canary.app/Contents/MacOS/Google Chrome Canary",
			"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
			"/Applications/Microsoft Edge Beta.app/Contents/MacOS/Microsoft Edge Beta",
			"/Applications/Microsoft Edge Dev.app/Contents/MacOS/Microsoft Edge Dev",
			"/Applications/Microsoft Edge Canary.app/Contents/MacOS/Microsoft Edge Canary",
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
			"/Applications/Brave Browser.app/Contents/MacOS/Brave Browser",
			"/Applications/Vivaldi.app/Contents/MacOS/Vivaldi",
			"/Applications/Opera.app/Contents/MacOS/Opera",
			"/Applications/Arc.app/Contents/MacOS/Arc",
			"google-chrome",
			"google-chrome-stable",
			"microsoft-edge",
			"microsoft-edge-stable",
			"chromium",
			"brave",
			"brave-browser",
			"vivaldi",
			"opera",
		}
	case "windows":
		return appendWindowsChromiumCandidates(nil)
	default:
		return []string{
			"/usr/bin/google-chrome-stable",
			"/usr/bin/google-chrome",
			"/usr/bin/microsoft-edge-stable",
			"/usr/bin/microsoft-edge",
			"/usr/bin/chromium",
			"/usr/bin/chromium-browser",
			"/usr/bin/ungoogled-chromium",
			"/usr/bin/brave-browser",
			"/usr/bin/brave",
			"/usr/bin/vivaldi",
			"/usr/bin/opera",
			"google-chrome-stable",
			"google-chrome",
			"microsoft-edge-stable",
			"microsoft-edge",
			"chromium",
			"chromium-browser",
			"ungoogled-chromium",
			"brave-browser",
			"brave",
			"vivaldi",
			"opera",
		}
	}
}

func appendWindowsChromiumCandidates(candidates []string) []string {
	programFiles := os.Getenv("PROGRAMFILES")
	programFilesX86 := os.Getenv("PROGRAMFILES(X86)")
	localAppData := os.Getenv("LOCALAPPDATA")
	for _, root := range []string{programFiles, programFilesX86, localAppData} {
		if root == "" {
			continue
		}
		candidates = append(candidates,
			filepath.Join(root, "Google", "Chrome", "Application", "chrome.exe"),
			filepath.Join(root, "Microsoft", "Edge", "Application", "msedge.exe"),
			filepath.Join(root, "Chromium", "Application", "chrome.exe"),
			filepath.Join(root, "BraveSoftware", "Brave-Browser", "Application", "brave.exe"),
			filepath.Join(root, "Vivaldi", "Application", "vivaldi.exe"),
			filepath.Join(root, "Programs", "Opera", "launcher.exe"),
		)
	}
	return append(candidates,
		"chrome.exe",
		"msedge.exe",
		"chromium.exe",
		"brave.exe",
		"vivaldi.exe",
		"opera.exe",
	)
}

func resolveBrowserExecutable(value string) (string, error) {
	if binary, err := exec.LookPath(value); err == nil {
		return binary, nil
	}
	info, err := os.Stat(value)
	if err != nil || info.IsDir() {
		return "", fmt.Errorf("browser executable does not exist")
	}
	return value, nil
}

func existingExecutable(candidate string) (string, bool) {
	if strings.ContainsAny(candidate, `/\`) {
		info, err := os.Stat(candidate)
		return candidate, err == nil && !info.IsDir()
	}
	binary, err := exec.LookPath(candidate)
	return binary, err == nil
}

// chromiumProfileDir returns (and creates) the Chromium browser profile
// directory. SLACKCLI_BROWSER_PROFILE is preferred; the old
// SLACKCLI_CHROME_PROFILE name remains supported.
func chromiumProfileDir() (string, error) {
	for _, name := range []string{"SLACKCLI_BROWSER_PROFILE", "SLACKCLI_CHROME_PROFILE"} {
		if override := os.Getenv(name); override != "" {
			return override, nil
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(home, ".config", "slackcli", "chrome-profile")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("cannot create Chromium browser profile dir %s: %w", dir, err)
	}
	return dir, nil
}

// chromeProfileDir is kept for package-local callers using the old helper.
// Deprecated: use chromiumProfileDir.
func chromeProfileDir() (string, error) {
	return chromiumProfileDir()
}

func launchChromium(binary, profileDir, targetURL string, port int, headless bool) (*exec.Cmd, error) {
	args := []string{
		fmt.Sprintf("--remote-debugging-port=%d", port),
		"--user-data-dir=" + profileDir,
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-sync",
	}
	if headless {
		args = append(args, "--headless")
	}
	args = append(args, targetURL)
	cmd := exec.Command(binary, args...)
	cmd.Stdout = nil
	cmd.Stderr = nil
	cmd.Stdin = nil
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return cmd, nil
}

// stopLaunchedChromium asks Chromium to close through CDP so profile-backed
// cookies and DBSC state are flushed. It force-kills only when CDP is gone or
// Chromium does not exit within the shutdown deadline.
func stopLaunchedChromium(cmd *exec.Cmd, port int) {
	if cmd == nil || cmd.Process == nil {
		return
	}

	if cdpReachable(port) {
		if err := cdpCloseBrowser(port); err != nil {
			slog.Debug("Chromium graceful close request failed", "err", err)
		}
	} else {
		_ = cmd.Process.Kill()
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	select {
	case err := <-done:
		if err != nil {
			slog.Debug("Chromium exited after close", "err", err)
		}
	case <-time.After(browserShutdownTimeout):
		slog.Warn("Chromium did not exit after graceful close; force-killing")
		_ = cmd.Process.Kill()
		<-done
	}
}

// cdpBrowserIsHeadless reports whether the browser on port runs headless.
// Headless Chromium names itself HeadlessChrome in its version and user agent.
func cdpBrowserIsHeadless(port int) bool {
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/json/version", port)) //nolint:noctx
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	var version struct {
		Browser   string `json:"Browser"`
		UserAgent string `json:"User-Agent"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&version); err != nil {
		return false
	}
	return isHeadlessVersion(version.Browser, version.UserAgent)
}

func isHeadlessVersion(browser, userAgent string) bool {
	return strings.Contains(browser, "Headless") || strings.Contains(userAgent, "HeadlessChrome")
}

// closeOrphanedHeadless closes a headless browser that slackcli did not
// launch in this process and waits for the CDP port to free up.
func closeOrphanedHeadless(ctx context.Context, port int) error {
	slog.Info("closing headless Chromium left by an interrupted session renewal", "port", port)
	if err := cdpCloseBrowser(port); err != nil {
		return fmt.Errorf("close leftover headless Chromium on port %d: %w\nQuit it and retry", port, err)
	}
	deadline := time.Now().Add(browserShutdownTimeout)
	for cdpReachable(port) {
		if time.Now().After(deadline) {
			return fmt.Errorf("leftover headless Chromium on port %d did not exit within %s\nQuit it and retry", port, browserShutdownTimeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	return nil
}

func cdpCloseBrowser(port int) error {
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/json/version", port)) //nolint:noctx
	if err != nil {
		return fmt.Errorf("get browser target: %w", err)
	}
	defer resp.Body.Close()

	var version struct {
		WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&version); err != nil {
		return fmt.Errorf("decode browser target: %w", err)
	}
	if version.WebSocketDebuggerURL == "" {
		return errors.New("browser target has no WebSocket debugger URL")
	}

	conn, err := cdpConnect(version.WebSocketDebuggerURL)
	if err != nil {
		return fmt.Errorf("connect to browser target: %w", err)
	}
	defer conn.Close()
	if _, err := conn.Send("Browser.close", nil); err != nil {
		return fmt.Errorf("Browser.close: %w", err)
	}
	return nil
}

// Deprecated: use launchChromium.
func launchChrome(binary, profileDir, targetURL string, port int) (*exec.Cmd, error) {
	return launchChromium(binary, profileDir, targetURL, port, false)
}

func cdpReachable(port int) bool {
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 500*time.Millisecond)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

func waitForCDP(ctx context.Context, port int, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	addr := fmt.Sprintf("http://127.0.0.1:%d/json/version", port)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		resp, err := http.Get(addr) //nolint:noctx
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				return nil
			}
		}
		time.Sleep(300 * time.Millisecond)
	}
	return fmt.Errorf("timed out waiting for Chromium browser on port %d (waited %s)", port, timeout)
}

// ── CDP page targeting ────────────────────────────────────────────────────────

type cdpTarget struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	URL  string `json:"url"`
	WS   string `json:"webSocketDebuggerUrl"`
}

// cdpFindOrOpenPage returns the target ID and WebSocket URL for a page on the
// workspace host. If none exists it navigates a spare tab or opens a new one.
func cdpFindOrOpenPage(port int, workspaceURL string) (targetID, wsURL string, err error) {
	addr := fmt.Sprintf("http://127.0.0.1:%d/json", port)
	resp, err := http.Get(addr) //nolint:noctx
	if err != nil {
		return "", "", fmt.Errorf("cannot reach CDP on port %d: %w", port, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)

	var targets []cdpTarget
	if jerr := json.Unmarshal(body, &targets); jerr != nil {
		return "", "", fmt.Errorf("invalid CDP /json response: %w", jerr)
	}

	u, _ := url.Parse(workspaceURL)
	host := ""
	if u != nil {
		host = u.Host
	}

	// Prefer an existing tab already on the workspace host.
	for _, t := range targets {
		if t.Type == "page" && t.WS != "" && host != "" && strings.Contains(t.URL, host) {
			return t.ID, t.WS, nil
		}
	}

	// Navigate a spare tab.
	for _, t := range targets {
		if t.Type == "page" && t.WS != "" {
			conn, cerr := cdpConnect(t.WS)
			if cerr != nil {
				continue
			}
			_, _ = conn.Send("Page.navigate", map[string]any{"url": workspaceURL})
			conn.Close()
			return t.ID, t.WS, nil
		}
	}

	// Open a new tab.
	newResp, nerr := http.Get(fmt.Sprintf("http://127.0.0.1:%d/json/new?%s", port, url.QueryEscape(workspaceURL))) //nolint:noctx
	if nerr != nil {
		return "", "", fmt.Errorf("could not open new Chromium browser tab: %w", nerr)
	}
	defer newResp.Body.Close()
	newBody, _ := io.ReadAll(newResp.Body)
	var newTarget cdpTarget
	if jerr := json.Unmarshal(newBody, &newTarget); jerr != nil || newTarget.WS == "" {
		return "", "", fmt.Errorf("could not determine WebSocket URL for new tab")
	}
	return newTarget.ID, newTarget.WS, nil
}

func cdpCloseTab(port int, targetID string) {
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/json/close/%s", port, targetID)) //nolint:noctx
	if err != nil {
		return
	}
	resp.Body.Close()
}

// ── Minimal RFC 6455 WebSocket client for CDP ─────────────────────────────────

type cdpConn struct {
	conn    net.Conn
	reader  *bufio.Reader
	writeMu sync.Mutex

	nextID int
	idMu   sync.Mutex

	pendingMu sync.Mutex
	pending   map[int]chan json.RawMessage

	eventMu      sync.Mutex
	eventHandler func(method string, params json.RawMessage)

	closed int32
}

func cdpConnect(wsURL string) (*cdpConn, error) {
	u, err := url.Parse(wsURL)
	if err != nil {
		return nil, fmt.Errorf("invalid CDP WebSocket URL %q: %w", wsURL, err)
	}
	host := u.Host
	if !strings.Contains(host, ":") {
		host += ":80"
	}

	conn, err := net.DialTimeout("tcp", host, 10*time.Second)
	if err != nil {
		return nil, fmt.Errorf("TCP dial %s: %w", host, err)
	}

	keyBytes := make([]byte, 16)
	if _, rerr := rand.Read(keyBytes); rerr != nil {
		conn.Close()
		return nil, fmt.Errorf("rand: %w", rerr)
	}
	key := base64.StdEncoding.EncodeToString(keyBytes)
	path := u.RequestURI()
	if path == "" {
		path = "/"
	}
	handshake := fmt.Sprintf(
		"GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n",
		path, u.Host, key,
	)
	if _, werr := io.WriteString(conn, handshake); werr != nil {
		conn.Close()
		return nil, fmt.Errorf("WebSocket handshake write: %w", werr)
	}

	reader := bufio.NewReaderSize(conn, 128*1024)
	statusLine, rerr := reader.ReadString('\n')
	if rerr != nil {
		conn.Close()
		return nil, fmt.Errorf("WebSocket handshake read: %w", rerr)
	}
	if !strings.Contains(statusLine, "101") {
		conn.Close()
		return nil, fmt.Errorf("WebSocket upgrade rejected: %s", strings.TrimSpace(statusLine))
	}
	for {
		line, lerr := reader.ReadString('\n')
		if lerr != nil {
			conn.Close()
			return nil, fmt.Errorf("WebSocket header read: %w", lerr)
		}
		if line == "\r\n" {
			break
		}
	}

	c := &cdpConn{
		conn:    conn,
		reader:  reader,
		pending: make(map[int]chan json.RawMessage),
	}
	go c.mux()
	return c, nil
}

func (c *cdpConn) OnEvent(fn func(method string, params json.RawMessage)) {
	c.eventMu.Lock()
	c.eventHandler = fn
	c.eventMu.Unlock()
}

func (c *cdpConn) mux() {
	for {
		payload, err := c.readFrame()
		if err != nil {
			atomic.StoreInt32(&c.closed, 1)
			c.pendingMu.Lock()
			for _, ch := range c.pending {
				close(ch)
			}
			c.pending = make(map[int]chan json.RawMessage)
			c.pendingMu.Unlock()
			return
		}

		var envelope struct {
			ID     *int            `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if jerr := json.Unmarshal(payload, &envelope); jerr != nil {
			continue
		}

		if envelope.ID != nil {
			c.pendingMu.Lock()
			ch, ok := c.pending[*envelope.ID]
			if ok {
				delete(c.pending, *envelope.ID)
			}
			c.pendingMu.Unlock()
			if ok {
				ch <- payload
			}
			continue
		}

		if envelope.Method != "" {
			c.eventMu.Lock()
			h := c.eventHandler
			c.eventMu.Unlock()
			if h != nil {
				h(envelope.Method, envelope.Params)
			}
		}
	}
}

func (c *cdpConn) Send(method string, params map[string]any) (json.RawMessage, error) {
	if atomic.LoadInt32(&c.closed) != 0 {
		return nil, fmt.Errorf("CDP connection closed")
	}

	c.idMu.Lock()
	c.nextID++
	id := c.nextID
	c.idMu.Unlock()

	ch := make(chan json.RawMessage, 1)
	c.pendingMu.Lock()
	c.pending[id] = ch
	c.pendingMu.Unlock()

	msg := map[string]any{"id": id, "method": method}
	if params != nil {
		msg["params"] = params
	}
	data, err := json.Marshal(msg)
	if err != nil {
		c.pendingMu.Lock()
		delete(c.pending, id)
		c.pendingMu.Unlock()
		return nil, err
	}
	if werr := c.writeFrame(data); werr != nil {
		c.pendingMu.Lock()
		delete(c.pending, id)
		c.pendingMu.Unlock()
		return nil, werr
	}

	payload, ok := <-ch
	if !ok {
		return nil, fmt.Errorf("CDP connection closed while waiting for %s response", method)
	}

	var env struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if jerr := json.Unmarshal(payload, &env); jerr != nil {
		return nil, jerr
	}
	if env.Error != nil {
		return nil, fmt.Errorf("CDP error: %s", env.Error.Message)
	}
	return env.Result, nil
}

func (c *cdpConn) Close() {
	c.writeFrame(nil) //nolint:errcheck
	c.conn.Close()
}

func (c *cdpConn) writeFrame(data []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	var header [10]byte
	headerLen := 2

	if data == nil {
		// Close frame.
		header[0] = 0x88
		header[1] = 0x80
		mask := header[2:6]
		if _, err := rand.Read(mask); err != nil {
			return err
		}
		headerLen = 6
		_, err := c.conn.Write(header[:headerLen])
		return err
	}

	header[0] = 0x81 // text frame, FIN
	l := len(data)
	switch {
	case l <= 125:
		header[1] = byte(l) | 0x80
		headerLen = 2
	case l <= 65535:
		header[1] = 126 | 0x80
		header[2] = byte(l >> 8)
		header[3] = byte(l)
		headerLen = 4
	default:
		header[1] = 127 | 0x80
		for i := 0; i < 8; i++ {
			header[2+i] = byte(l >> (56 - 8*i))
		}
		headerLen = 10
	}

	mask := make([]byte, 4)
	if _, err := rand.Read(mask); err != nil {
		return err
	}

	masked := make([]byte, l)
	for i, b := range data {
		masked[i] = b ^ mask[i%4]
	}

	buf := make([]byte, 0, headerLen+4+l)
	buf = append(buf, header[:headerLen]...)
	buf = append(buf, mask...)
	buf = append(buf, masked...)
	_, err := c.conn.Write(buf)
	return err
}

func (c *cdpConn) readFrame() ([]byte, error) {
	header := make([]byte, 2)
	if _, err := io.ReadFull(c.reader, header); err != nil {
		return nil, err
	}

	// opcode := header[0] & 0x0f  // we don't need it
	masked := (header[1] & 0x80) != 0
	payloadLen := int(header[1] & 0x7f)

	switch payloadLen {
	case 126:
		ext := make([]byte, 2)
		if _, err := io.ReadFull(c.reader, ext); err != nil {
			return nil, err
		}
		payloadLen = int(ext[0])<<8 | int(ext[1])
	case 127:
		ext := make([]byte, 8)
		if _, err := io.ReadFull(c.reader, ext); err != nil {
			return nil, err
		}
		payloadLen = 0
		for _, b := range ext {
			payloadLen = (payloadLen << 8) | int(b)
		}
	}

	var mask [4]byte
	if masked {
		if _, err := io.ReadFull(c.reader, mask[:]); err != nil {
			return nil, err
		}
	}

	payload := make([]byte, payloadLen)
	if _, err := io.ReadFull(c.reader, payload); err != nil {
		return nil, err
	}
	if masked {
		for i, b := range payload {
			payload[i] = b ^ mask[i%4]
		}
	}
	return payload, nil
}

// ── Helpers ───────────────────────────────────────────────────────────────────

// normalizeWorkspaceURL converts a workspace name or URL to a full HTTPS URL.
func normalizeWorkspaceURL(workspace string) (string, error) {
	workspace = strings.TrimSpace(workspace)
	if workspace == "" {
		return "", errors.New("workspace must not be empty")
	}
	if strings.HasPrefix(workspace, "https://") || strings.HasPrefix(workspace, "http://") {
		return workspace, nil
	}
	workspace = strings.TrimSuffix(workspace, ".slack.com")
	return "https://" + workspace + ".slack.com", nil
}

// extractTokenFromURL extracts a token from the query string of a URL.
func extractTokenFromURL(rawURL string) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", err
	}
	tok := u.Query().Get("token")
	if !tokenRE.MatchString(tok) {
		return "", nil
	}
	return tok, nil
}
