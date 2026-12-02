package slack

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	slackgo "github.com/slack-go/slack"
)

type fakeSessionProvider struct {
	current      SessionCredentials
	refreshed    SessionCredentials
	rejected     SessionCredentials
	currentCalls int
	refreshCalls int
}

func (p *fakeSessionProvider) Current(context.Context) (SessionCredentials, error) {
	p.currentCalls++
	return p.current, nil
}

func (p *fakeSessionProvider) Refresh(_ context.Context, rejected SessionCredentials) (SessionCredentials, error) {
	p.refreshCalls++
	p.rejected = rejected
	return p.refreshed, nil
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func TestSessionTransportRenewsAndReplaysRejectedWrite(t *testing.T) {
	provider := &fakeSessionProvider{
		current:   SessionCredentials{Workspace: "acme.slack.com", Cookie: "old-d", DBDCookie: "old-dbd"},
		refreshed: SessionCredentials{Workspace: "acme.slack.com", Cookie: "new-d", DBDCookie: "new-dbd"},
	}
	var cookies, bodies []string
	base := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		cookies = append(cookies, request.Header.Get("Cookie"))
		body, err := io.ReadAll(request.Body)
		if err != nil {
			t.Fatalf("read request body: %v", err)
		}
		bodies = append(bodies, string(body))
		status := http.StatusForbidden
		if len(cookies) == 2 {
			status = http.StatusOK
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader("response")), Request: request}, nil
	})
	transport := &sessionTransport{base: base, provider: provider}
	request, err := http.NewRequest(http.MethodPost, "https://api.slack.com/api/chat.postMessage", io.NopCloser(strings.NewReader("payload")))
	if err != nil {
		t.Fatal(err)
	}

	response, err := transport.RoundTrip(request)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", response.StatusCode)
	}
	if provider.refreshCalls != 1 {
		t.Fatalf("refresh calls = %d, want 1", provider.refreshCalls)
	}
	if got, want := strings.Join(cookies, ","), "d=old-d; dbd=old-dbd,d=new-d; dbd=new-dbd"; got != want {
		t.Fatalf("cookies = %q, want %q", got, want)
	}
	if got := strings.Join(bodies, ","); got != "payload,payload" {
		t.Fatalf("bodies = %q, want replayed payload", got)
	}
}

func TestSessionTransportDoesNotRenewNonSlack403(t *testing.T) {
	provider := &fakeSessionProvider{current: SessionCredentials{Workspace: "acme.slack.com", Cookie: "d"}}
	transport := &sessionTransport{
		provider: provider,
		base: roundTripFunc(func(request *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusForbidden, Body: io.NopCloser(strings.NewReader("denied")), Request: request}, nil
		}),
	}
	request, _ := http.NewRequest(http.MethodGet, "https://example.com/file", nil)
	response, err := transport.RoundTrip(request)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	defer response.Body.Close()
	if provider.refreshCalls != 0 {
		t.Fatalf("refresh calls = %d, want 0", provider.refreshCalls)
	}
}

func TestSessionTransportSecond403ReturnsReauthGuidance(t *testing.T) {
	provider := &fakeSessionProvider{
		current:   SessionCredentials{Workspace: "acme.slack.com", Cookie: "old-d", DBDCookie: "old-dbd"},
		refreshed: SessionCredentials{Workspace: "acme.slack.com", Cookie: "new-d", DBDCookie: "new-dbd"},
	}
	transport := &sessionTransport{
		provider: provider,
		base: roundTripFunc(func(request *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusForbidden, Body: io.NopCloser(strings.NewReader("denied")), Request: request}, nil
		}),
	}
	request, _ := http.NewRequest(http.MethodGet, "https://slack.com/api/auth.test", nil)
	_, err := transport.RoundTrip(request)
	if err == nil || !strings.Contains(err.Error(), "auth reauth --workspace acme.slack.com") {
		t.Fatalf("RoundTrip error = %v, want reauth guidance", err)
	}
	if provider.refreshCalls != 1 {
		t.Fatalf("refresh calls = %d, want 1", provider.refreshCalls)
	}
}

func TestNewSessionClientUsesProviderCookies(t *testing.T) {
	var cookie string
	provider := &fakeSessionProvider{current: SessionCredentials{
		Workspace: "acme.slack.com",
		Cookie:    "current-d",
		DBDCookie: "current-dbd",
	}}
	client := NewSessionClient("xoxc-test", provider, slackgo.OptionAPIURL("https://slack.com/api/"))
	// Swap only the network layer so the request still targets a Slack host,
	// the only kind of host that receives session cookies.
	client.httpClient.Transport.(*sessionTransport).base = roundTripFunc(func(request *http.Request) (*http.Response, error) {
		cookie = request.Header.Get("Cookie")
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"ok":true}`)),
			Request:    request,
		}, nil
	})

	result, err := client.AuthTest()
	if err != nil {
		t.Fatalf("AuthTest: %v", err)
	}
	if !result.OK {
		t.Fatal("AuthTest returned OK=false")
	}
	if cookie != "d=current-d; dbd=current-dbd" {
		t.Fatalf("Cookie = %q, want current d and dbd", cookie)
	}
}

func forbiddenTransport(provider SessionProvider, cookies *[]string) *sessionTransport {
	return &sessionTransport{
		provider: provider,
		base: roundTripFunc(func(request *http.Request) (*http.Response, error) {
			if cookies != nil {
				*cookies = append(*cookies, request.Header.Get("Cookie"))
			}
			return &http.Response{StatusCode: http.StatusForbidden, Body: io.NopCloser(strings.NewReader("denied")), Request: request}, nil
		}),
	}
}

func TestSessionTransportNeverSendsCookiesToOtherHosts(t *testing.T) {
	provider := &fakeSessionProvider{current: SessionCredentials{Workspace: "acme.slack.com", Cookie: "d", DBDCookie: "dbd"}}
	var cookies []string
	transport := forbiddenTransport(provider, &cookies)
	request, _ := http.NewRequest(http.MethodGet, "https://files.example.com/download", nil)
	request.Header.Set("Cookie", "d=leaked")

	response, err := transport.RoundTrip(request)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	response.Body.Close()
	if len(cookies) != 1 || cookies[0] != "" {
		t.Fatalf("cookies sent to non-Slack host = %q, want none", cookies)
	}
	if provider.currentCalls != 0 || provider.refreshCalls != 0 {
		t.Fatalf("provider calls = %d current, %d refresh; want none", provider.currentCalls, provider.refreshCalls)
	}
}

func TestSessionTransportDoesNotRenewFileHost403(t *testing.T) {
	provider := &fakeSessionProvider{current: SessionCredentials{Workspace: "acme.slack.com", Cookie: "d", DBDCookie: "dbd"}}
	transport := forbiddenTransport(provider, nil)
	request, _ := http.NewRequest(http.MethodGet, "https://files.slack.com/files-pri/T1-F1/secret.pdf", nil)

	response, err := transport.RoundTrip(request)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want original 403", response.StatusCode)
	}
	if provider.refreshCalls != 0 {
		t.Fatalf("refresh calls = %d, want 0 for a file permission denial", provider.refreshCalls)
	}
}

func TestSessionTransportSessionWithoutDBDAdvertisesReauth(t *testing.T) {
	provider := &fakeSessionProvider{current: SessionCredentials{Workspace: "acme.slack.com", Cookie: "d"}}
	transport := forbiddenTransport(provider, nil)
	request, _ := http.NewRequest(http.MethodPost, "https://slack.com/api/auth.test", nil)

	_, err := transport.RoundTrip(request)
	if err == nil || !strings.Contains(err.Error(), "Run: slackcli auth reauth --workspace acme.slack.com") {
		t.Fatalf("RoundTrip error = %v, want reauth guidance", err)
	}
	if provider.refreshCalls != 0 {
		t.Fatalf("refresh calls = %d, want 0 without DBSC evidence", provider.refreshCalls)
	}
}

func TestSessionTransportPassesRejectedCredentialsToRefresh(t *testing.T) {
	current := SessionCredentials{Workspace: "acme.slack.com", Cookie: "old-d", DBDCookie: "old-dbd"}
	provider := &fakeSessionProvider{current: current, refreshed: current}
	transport := forbiddenTransport(provider, nil)
	request, _ := http.NewRequest(http.MethodPost, "https://slack.com/api/auth.test", nil)

	_, _ = transport.RoundTrip(request)
	if provider.rejected != current {
		t.Fatalf("Refresh rejected = %+v, want %+v", provider.rejected, current)
	}
}
