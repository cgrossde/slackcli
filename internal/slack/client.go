// Package slack provides a Slack Web API client that authenticates with
// browser-extracted credentials rather than a bot token. It wraps
// github.com/slack-go/slack and injects Slack's d and optional DBSC-bound dbd
// cookies on every request.
package slack

import (
	"fmt"
	"io"
	"net/http"
	"time"

	utls "github.com/refraction-networking/utls"
	"github.com/rusq/chttp/v2"
	"github.com/rusq/chttp/v2/transport"
	slackgo "github.com/slack-go/slack"
)

// chromeUA matches the Chromium version bundled with playwright-go v0.5700.1
// (Chrome/143) so the TLS fingerprint and User-Agent are consistent across
// the login browser session and subsequent API calls.
const chromeUA = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/143.0.7499.4 Safari/537.36"

// Client calls the Slack Web API using browser session credentials.
type Client struct {
	api                 *slackgo.Client
	token               string          // xoxc token, retained for edge API calls
	cookie              string          // d cookie value, retained for static WebSocket dial
	dbdCookie           string          // optional DBSC-bound cookie, retained for static WebSocket dial
	httpClient          *http.Client    // shared transport used for both slack-go and edge API
	session             SessionProvider // optional automatic DBSC renewal source
	grantedConversation string          // set by AllowConversation after send key verification
}

// NewClient creates a client for the given xoxc token, d cookie value, and
// optional DBSC-bound dbd cookie value. The client uses a uTLS transport that
// emulates Chrome's TLS ClientHello and HTTP/2 framing to avoid session
// revocation from TLS/HTTP fingerprinting. opts are passed through to slack.New
// and are intended for tests, for example slack.OptionAPIURL.
func NewClient(token, cookie, dbdCookie string, opts ...slackgo.Option) *Client {
	cookies := []*http.Cookie{{
		Name:   "d",
		Value:  cookie,
		Domain: ".slack.com",
		Path:   "/",
	}}
	if dbdCookie != "" {
		cookies = append(cookies, &http.Cookie{
			Name:   "dbd",
			Value:  dbdCookie,
			Domain: ".slack.com",
			Path:   "/",
		})
	}

	httpClient, err := newFingerprintClient(cookies)
	if err != nil {
		// Fallback: uTLS setup failed (unsupported platform). Use a plain
		// cookie transport so browser-session cookies are still injected.
		httpClient = newPlainCookieClient(cookie, dbdCookie)
		httpClient.Transport = newChromeHeaderTransport(httpClient.Transport)
	}

	allOpts := append([]slackgo.Option{slackgo.OptionHTTPClient(httpClient)}, opts...)
	return &Client{
		api:        slackgo.New(token, allOpts...),
		token:      token,
		cookie:     cookie,
		dbdCookie:  dbdCookie,
		httpClient: httpClient,
	}
}

func newFingerprintClient(cookies []*http.Cookie) (*http.Client, error) {
	httpClient, err := chttp.New(
		"https://slack.com",
		cookies,
		chttp.WithUTLS(&utls.Config{}),
		chttp.WithUserAgent(chromeUA),
	)
	if err != nil {
		return nil, err
	}
	httpClient.Transport = newChromeHeaderTransport(httpClient.Transport)
	httpClient.Timeout = 15 * time.Second
	return httpClient, nil
}

// NewClientWithHTTP creates a Client using a caller-supplied http.Client.
// Intended for tests that need to inject an httptest TLS client.
func NewClientWithHTTP(token, cookie string, httpClient *http.Client) *Client {
	allOpts := []slackgo.Option{slackgo.OptionHTTPClient(httpClient)}
	return &Client{
		api:        slackgo.New(token, allOpts...),
		token:      token,
		cookie:     cookie,
		httpClient: httpClient,
	}
}

// newChromeHeaderTransport wraps rt and injects browser-specific request
// headers that Chrome sends on every XHR/fetch request to the Slack API.
func newChromeHeaderTransport(rt http.RoundTripper) http.RoundTripper {
	ft := transport.NewFuncTransport(rt)
	ft.BeforeReq = func(req *http.Request) {
		req.Header.Set("sec-ch-ua", `"Chromium";v="143", "Not_A Brand";v="24"`)
		req.Header.Set("sec-ch-ua-mobile", "?0")
		req.Header.Set("sec-ch-ua-platform", `"macOS"`)
		req.Header.Set("sec-fetch-dest", "empty")
		req.Header.Set("sec-fetch-mode", "cors")
		req.Header.Set("sec-fetch-site", "same-origin")
		req.Header.Set("Origin", "https://app.slack.com")
	}
	return ft
}

// cookieTransport wraps an http.RoundTripper and injects the browser-session
// cookies on every outbound request.
type cookieTransport struct {
	base         http.RoundTripper
	cookieHeader string
}

func (t *cookieTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	r.Header.Set("Cookie", t.cookieHeader)
	return t.base.RoundTrip(r)
}

// newPlainCookieClient returns a plain http.Client with browser-session cookie
// injection. Used as a fallback when uTLS initialisation fails.
func newPlainCookieClient(cookie, dbdCookie string) *http.Client {
	cookieHeader := "d=" + cookie
	if dbdCookie != "" {
		cookieHeader += "; dbd=" + dbdCookie
	}
	return &http.Client{
		Timeout: 15 * time.Second,
		Transport: &cookieTransport{
			base:         &http.Transport{},
			cookieHeader: cookieHeader,
		},
	}
}

// slackAPI exposes the underlying slack-go client for methods not wrapped here.
// Internal use only.
func (c *Client) slackAPI() *slackgo.Client {
	return c.api
}

// slackError converts a slack-go API error into a well-formed Go error.
// slack-go returns errors as plain strings from SlackErrorResponse; this
// wraps them so callers always get a non-nil error on failure.
func slackError(method, code string) error {
	return fmt.Errorf("%s: %s", method, code)
}

// FetchFileBytes downloads a Slack private file URL using the authenticated
// httpClient (cookie injected). Returns the raw bytes and the Content-Type
// header value. Callers should check the content-type before rendering.
func (c *Client) FetchFileBytes(url string) ([]byte, string, error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, "", fmt.Errorf("building file request: %w", err)
	}
	// Slack requires the xoxc token as an Authorization header for url_private.
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("fetching file: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("fetching file: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, "", fmt.Errorf("reading file body: %w", err)
	}
	return data, resp.Header.Get("Content-Type"), nil
}

// GetFileInfo returns the File metadata for the given file ID, including
// URLPrivate which is needed to download the file content.
func (c *Client) GetFileInfo(fileID string) (File, error) {
	f, _, _, err := c.api.GetFileInfo(fileID, 0, 0)
	if err != nil {
		return File{}, fmt.Errorf("files.info %s: %w", fileID, err)
	}
	return File{
		ID:         f.ID,
		Name:       f.Name,
		Title:      f.Title,
		PrettyType: f.PrettyType,
		Filetype:   f.Filetype,
		Mimetype:   f.Mimetype,
		Permalink:  f.Permalink,
		URLPrivate: f.URLPrivate,
	}, nil
}

// Canvas holds the content and metadata of a Slack canvas.
type Canvas struct {
	FileID   string // Slack file ID, e.g. "F0BU80G8PB2"
	Title    string // canvas title
	Content  string // raw HTML export (Quip format)
	Filetype string // "canvas" or similar
}

// GetCanvas fetches the content of a Slack canvas by file ID.
// It calls files.info to retrieve the private download URL, then
// downloads the canvas content (markdown) using the authenticated client.
// Returns ErrNotACanvas when the file is not a canvas/doc type.
func (c *Client) GetCanvas(fileID string) (Canvas, error) {
	info, err := c.GetFileInfo(fileID)
	if err != nil {
		return Canvas{}, err
	}
	// Canvas files have filetype "canvas" or mode "quip".
	// Require a private URL to download content.
	if info.URLPrivate == "" {
		return Canvas{}, fmt.Errorf("canvas %s: no private URL available (filetype: %s)", fileID, info.Filetype)
	}
	data, _, err := c.FetchFileBytes(info.URLPrivate)
	if err != nil {
		return Canvas{}, fmt.Errorf("canvas %s: download content: %w", fileID, err)
	}
	return Canvas{
		FileID:   info.ID,
		Title:    info.Title,
		Content:  string(data),
		Filetype: info.Filetype,
	}, nil
}
