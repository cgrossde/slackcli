package browser

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFindChromiumBinaryOverride(t *testing.T) {
	dir := t.TempDir()
	browser := filepath.Join(dir, "microsoft-edge")
	if err := os.WriteFile(browser, []byte("browser"), 0o700); err != nil {
		t.Fatal(err)
	}

	t.Setenv("SLACKCLI_BROWSER", browser)
	t.Setenv("CHROME_APP", "")

	got, err := FindChromiumBinary()
	if err != nil {
		t.Fatalf("FindChromiumBinary() error = %v", err)
	}
	if got != browser {
		t.Errorf("FindChromiumBinary() = %q, want %q", got, browser)
	}
}

func TestFindChromiumBinaryLegacyOverride(t *testing.T) {
	dir := t.TempDir()
	browser := filepath.Join(dir, "chrome")
	if err := os.WriteFile(browser, []byte("browser"), 0o700); err != nil {
		t.Fatal(err)
	}

	t.Setenv("SLACKCLI_BROWSER", "")
	t.Setenv("CHROME_APP", browser)

	got, err := FindChromiumBinary()
	if err != nil {
		t.Fatalf("FindChromiumBinary() error = %v", err)
	}
	if got != browser {
		t.Errorf("FindChromiumBinary() = %q, want %q", got, browser)
	}
}

func TestChromiumCandidatesIncludeCommonBrowsers(t *testing.T) {
	tests := []struct {
		goos       string
		wantValues []string
	}{
		{
			goos:       "darwin",
			wantValues: []string{"Microsoft Edge.app", "Google Chrome.app", "Chromium.app", "Brave Browser.app"},
		},
		{
			goos:       "linux",
			wantValues: []string{"microsoft-edge", "google-chrome", "chromium", "brave"},
		},
		{
			goos:       "windows",
			wantValues: []string{"msedge.exe", "chrome.exe", "chromium.exe", "brave.exe"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.goos, func(t *testing.T) {
			candidates := strings.Join(chromiumCandidates(tt.goos), "\n")
			for _, want := range tt.wantValues {
				if !strings.Contains(candidates, want) {
					t.Errorf("chromiumCandidates(%q) does not contain %q", tt.goos, want)
				}
			}
		})
	}
}

func TestTokenRE(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input string
		want  bool
	}{
		{
			name:  "valid xoxc token 64-char suffix",
			input: "xoxc-1234567890-9876543210-1122334455-abcdef1234567890abcdef1234567890abcdef1234567890abcdef1234567890",
			want:  true,
		},
		{
			name:  "valid xoxc token short suffix",
			input: "xoxc-123-456-789-abcdef1234",
			want:  true,
		},
		{
			name:  "xoxb token not matched",
			input: "xoxb-1234567890-9876543210-abcdef1234567890abcdef1234567890abcdef1234567890abcdef1234567890",
			want:  false,
		},
		{
			name:  "empty string",
			input: "",
			want:  false,
		},
		{
			name:  "uppercase hex rejected",
			input: "xoxc-1234567890-9876543210-1122334455-ABCDEF1234567890ABCDEF1234567890ABCDEF1234567890ABCDEF1234567890",
			want:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := tokenRE.MatchString(tt.input)
			if got != tt.want {
				t.Errorf("tokenRE.MatchString(%q) = %v, want %v", tt.input, got, tt.want)
			}
		})
	}
}

func TestNormalizeWorkspaceURL(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		input     string
		want      string
		wantError bool
	}{
		{
			name:  "bare name",
			input: "myorg",
			want:  "https://myorg.slack.com",
		},
		{
			name:  "name with .slack.com suffix",
			input: "myorg.slack.com",
			want:  "https://myorg.slack.com",
		},
		{
			name:  "full https URL",
			input: "https://myorg.slack.com",
			want:  "https://myorg.slack.com",
		},
		{
			name:  "full https URL with path",
			input: "https://myorg.slack.com/messages/general",
			want:  "https://myorg.slack.com/messages/general",
		},
		{
			name:  "enterprise URL passed through",
			input: "https://mycompany.enterprise.slack.com",
			want:  "https://mycompany.enterprise.slack.com",
		},
		{
			name:      "empty string",
			input:     "",
			wantError: true,
		},
		{
			name:      "whitespace only",
			input:     "   ",
			wantError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := normalizeWorkspaceURL(tt.input)
			if tt.wantError {
				if err == nil {
					t.Errorf("normalizeWorkspaceURL(%q) expected error, got nil (result: %q)", tt.input, got)
				}
				return
			}
			if err != nil {
				t.Errorf("normalizeWorkspaceURL(%q) unexpected error: %v", tt.input, err)
				return
			}
			if got != tt.want {
				t.Errorf("normalizeWorkspaceURL(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestExtractTokenFromURL(t *testing.T) {
	t.Parallel()

	validToken := "xoxc-1234567890-9876543210-1122334455-abcdef1234567890abcdef1234567890abcdef1234567890abcdef1234567890"

	tests := []struct {
		name      string
		input     string
		want      string
		wantError bool
	}{
		{
			name:  "token in query string",
			input: "https://myorg.slack.com/api/auth.test?token=" + validToken,
			want:  validToken,
		},
		{
			name:  "no token param",
			input: "https://myorg.slack.com/api/auth.test?foo=bar",
			want:  "",
		},
		{
			name:  "token param with invalid value",
			input: "https://myorg.slack.com/api/auth.test?token=xoxb-bad",
			want:  "",
		},
		{
			name:      "malformed URL",
			input:     "://bad url",
			wantError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := extractTokenFromURL(tt.input)
			if tt.wantError {
				if err == nil {
					t.Errorf("extractTokenFromURL(%q) expected error, got nil", tt.input)
				}
				return
			}
			if err != nil {
				t.Errorf("extractTokenFromURL(%q) unexpected error: %v", tt.input, err)
				return
			}
			if got != tt.want {
				t.Errorf("extractTokenFromURL(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestParseSlackCookies(t *testing.T) {
	t.Parallel()

	type cookie struct {
		Name    string  `json:"name"`
		Value   string  `json:"value"`
		Domain  string  `json:"domain"`
		Path    string  `json:"path"`
		Expires float64 `json:"expires"`
	}
	makeCookies := func(cookies []cookie) json.RawMessage {
		b, _ := json.Marshal(struct {
			Cookies []cookie `json:"cookies"`
		}{Cookies: cookies})
		return b
	}

	expires := float64(time.Date(2026, time.December, 2, 12, 30, 0, 0, time.UTC).Unix())
	tests := []struct {
		name    string
		input   json.RawMessage
		wantD   string
		wantDBD BrowserCookie
	}{
		{
			name: "d and dbd cookies",
			input: makeCookies([]cookie{
				{Name: "other", Value: "v1", Domain: ".slack.com", Path: "/"},
				{Name: "d", Value: "xoxd-example", Domain: ".slack.com", Path: "/"},
				{Name: "dbd", Value: "bound-session", Domain: ".slack.com", Path: "/", Expires: expires},
			}),
			wantD: "xoxd-example",
			wantDBD: BrowserCookie{
				Value:     "bound-session",
				Domain:    ".slack.com",
				Path:      "/",
				ExpiresAt: time.Unix(int64(expires), 0).UTC(),
			},
		},
		{
			name: "optional dbd absent",
			input: makeCookies([]cookie{
				{Name: "d", Value: "xoxd-example", Domain: "app.slack.com", Path: "/"},
			}),
			wantD: "xoxd-example",
		},
		{
			name: "wrong domain ignored",
			input: makeCookies([]cookie{
				{Name: "d", Value: "xoxd-wrong", Domain: ".otherdomain.com", Path: "/"},
				{Name: "dbd", Value: "wrong", Domain: ".otherdomain.com", Path: "/"},
			}),
		},
		{name: "malformed response", input: json.RawMessage(`{"cookies":`)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			gotD, gotDBD := parseSlackCookies(tt.input)
			if gotD != tt.wantD {
				t.Errorf("d cookie = %q, want %q", gotD, tt.wantD)
			}
			if gotDBD != tt.wantDBD {
				t.Errorf("dbd cookie = %+v, want %+v", gotDBD, tt.wantDBD)
			}
		})
	}
}

func TestIsHeadlessVersion(t *testing.T) {
	tests := []struct {
		browser, userAgent string
		want               bool
	}{
		{"HeadlessChrome/131.0.6778.86", "Mozilla/5.0 HeadlessChrome/131.0.6778.86 Safari/537.36", true},
		{"Chrome/131.0.6778.86", "Mozilla/5.0 HeadlessChrome/131.0.6778.86 Safari/537.36", true},
		{"Chrome/131.0.6778.86", "Mozilla/5.0 Chrome/131.0.6778.86 Safari/537.36", false},
	}
	for _, tt := range tests {
		if got := isHeadlessVersion(tt.browser, tt.userAgent); got != tt.want {
			t.Errorf("isHeadlessVersion(%q, %q) = %v, want %v", tt.browser, tt.userAgent, got, tt.want)
		}
	}
}

func TestPickWorkspaceLaunchURL(t *testing.T) {
	tests := []struct {
		name    string
		hrefs   []string
		orgHost string
		want    string
	}{
		{
			name: "web client link wins over sibling host",
			hrefs: []string{
				"https://sap.enterprise.slack.com/",
				"https://sap-btp.enterprise.slack.com/",
				"https://app.slack.com/client/T012AB3CD",
			},
			orgHost: "sap.enterprise.slack.com",
			want:    "https://app.slack.com/client/T012AB3CD",
		},
		{
			name: "sibling workspace host in the same organization",
			hrefs: []string{
				"https://slack.com/help",
				"https://sap.enterprise.slack.com/admin",
				"https://sap-btp.enterprise.slack.com/",
			},
			orgHost: "sap.enterprise.slack.com",
			want:    "https://sap-btp.enterprise.slack.com/",
		},
		{
			name:    "bare web client link is not a workspace",
			hrefs:   []string{"https://app.slack.com/client/", "https://slack.com/intl/en-gb/"},
			orgHost: "sap.enterprise.slack.com",
			want:    "",
		},
		{
			name:    "plain workspace never treats other slack.com hosts as siblings",
			hrefs:   []string{"https://status.slack.com/", "https://api.slack.com/"},
			orgHost: "acme.slack.com",
			want:    "",
		},
		{
			name:    "non-https links are ignored",
			hrefs:   []string{"slack://open?team=T1", "http://app.slack.com/client/T1"},
			orgHost: "sap.enterprise.slack.com",
			want:    "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := pickWorkspaceLaunchURL(tt.hrefs, tt.orgHost); got != tt.want {
				t.Fatalf("pickWorkspaceLaunchURL() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestIsSlackPageURL(t *testing.T) {
	tests := map[string]bool{
		"https://app.slack.com/client/T1":   true,
		"https://sap.enterprise.slack.com/": true,
		"https://slack.com/signin":          true,
		"https://evil-slack.com/":           false,
		"https://slack.com.example.com/":    false,
		"chrome://newtab/":                  false,
		"http://app.slack.com/client/T1":    false,
	}
	for rawURL, want := range tests {
		if got := isSlackPageURL(rawURL); got != want {
			t.Errorf("isSlackPageURL(%q) = %v, want %v", rawURL, got, want)
		}
	}
}

func TestOnHost(t *testing.T) {
	if !onHost("https://SAP.enterprise.slack.com/", "sap.enterprise.slack.com") {
		t.Error("onHost should match the organization host case-insensitively")
	}
	if onHost("https://app.slack.com/client/T1", "sap.enterprise.slack.com") {
		t.Error("onHost matched a different host")
	}
	if onHost("https://sap.enterprise.slack.com/", "") {
		t.Error("onHost matched an empty host")
	}
}
