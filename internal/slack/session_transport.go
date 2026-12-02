package slack

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	slackgo "github.com/slack-go/slack"
)

const sessionRequestTimeout = 15 * time.Second

// SessionCredentials is the mutable cookie portion of a browser session.
type SessionCredentials struct {
	Workspace string
	Cookie    string
	DBDCookie string
}

// SessionProvider supplies current browser cookies and performs a forced DBSC
// refresh after Slack rejects a request. Refresh receives the credentials that
// were rejected so concurrent callers can reuse a renewal that already
// replaced them instead of starting another one.
type SessionProvider interface {
	Current(context.Context) (SessionCredentials, error)
	Refresh(ctx context.Context, rejected SessionCredentials) (SessionCredentials, error)
}

// NewSessionClient creates a Slack client whose HTTP and WebSocket requests
// automatically use current browser cookies. The xoxc token remains stable;
// interactive authentication is required when Slack invalidates it.
func NewSessionClient(token string, provider SessionProvider, opts ...slackgo.Option) *Client {
	httpClient, err := newFingerprintClient(nil)
	if err != nil {
		httpClient = &http.Client{
			Transport: newChromeHeaderTransport(&http.Transport{}),
			Timeout:   15 * time.Second,
		}
	}
	httpClient.Transport = &sessionTransport{
		base:     httpClient.Transport,
		provider: provider,
	}
	httpClient.Timeout = 0 // network attempts are bounded below; renewal has its own context

	allOpts := append([]slackgo.Option{slackgo.OptionHTTPClient(httpClient)}, opts...)
	return &Client{
		api:        slackgo.New(token, allOpts...),
		token:      token,
		httpClient: httpClient,
		session:    provider,
	}
}

type sessionTransport struct {
	base     http.RoundTripper
	provider SessionProvider
}

func (t *sessionTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// Browser session cookies belong to Slack only. Requests to any other host,
	// including cross-domain redirect hops, are sent without them.
	if !isSlackHost(req.URL.Hostname()) {
		outbound := req.Clone(req.Context())
		outbound.Header.Del("Cookie")
		return roundTripSessionAttempt(t.base, outbound)
	}

	credentials, err := t.provider.Current(req.Context())
	if err != nil {
		return nil, err
	}

	first, replay, err := makeReplayable(req)
	if err != nil {
		return nil, err
	}
	setSessionCookies(first, credentials)
	response, err := roundTripSessionAttempt(t.base, first)
	if err != nil {
		return nil, err
	}
	if !isDBSCRejection(req, response, credentials) {
		if isSessionRejection(req, response) {
			// A Web API 403 without dbd cannot be renewed automatically, but
			// interactive login captures a fresh session, including dbd when
			// the workspace now uses DBSC.
			closeResponse(response)
			return nil, fmt.Errorf(
				"Slack rejected the browser session for %s (HTTP 403)\nRun: slackcli auth reauth --workspace %s",
				credentials.Workspace,
				credentials.Workspace,
			)
		}
		return response, nil
	}
	closeResponse(response)

	credentials, err = t.provider.Refresh(req.Context(), credentials)
	if err != nil {
		return nil, err
	}
	retry, err := replay()
	if err != nil {
		return nil, fmt.Errorf("replay request after Slack session renewal: %w", err)
	}
	setSessionCookies(retry, credentials)
	response, err = roundTripSessionAttempt(t.base, retry)
	if err != nil {
		return nil, err
	}
	if response.StatusCode == http.StatusForbidden {
		closeResponse(response)
		return nil, fmt.Errorf(
			"Slack rejected the renewed browser session for %s (HTTP 403)\nRun: slackcli auth reauth --workspace %s",
			credentials.Workspace,
			credentials.Workspace,
		)
	}
	return response, nil
}

// isDBSCRejection reports whether a response is Slack rejecting a DBSC-bound
// browser session. Only Web API calls made with a dbd cookie qualify: a 403
// from a file host is an ordinary permission denial, and a session without dbd
// has no DBSC binding that renewal could repair.
func isDBSCRejection(req *http.Request, response *http.Response, credentials SessionCredentials) bool {
	return isSessionRejection(req, response) && credentials.DBDCookie != ""
}

// isSessionRejection reports whether Slack refused a Web API call with HTTP
// 403, which Slack uses for a rejected browser session. File hosts are
// excluded: their 403 is a permission denial on one file.
func isSessionRejection(req *http.Request, response *http.Response) bool {
	return response.StatusCode == http.StatusForbidden && strings.HasPrefix(req.URL.Path, "/api/")
}

func roundTripSessionAttempt(base http.RoundTripper, request *http.Request) (*http.Response, error) {
	ctx, cancel := context.WithTimeout(request.Context(), sessionRequestTimeout)
	attempt := request.Clone(ctx)
	attempt.Body = request.Body
	response, err := base.RoundTrip(attempt)
	if err != nil {
		cancel()
		return nil, err
	}
	if response.Body == nil {
		cancel()
		return response, nil
	}
	response.Body = &cancelOnCloseBody{ReadCloser: response.Body, cancel: cancel}
	return response, nil
}

type cancelOnCloseBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (body *cancelOnCloseBody) Close() error {
	err := body.ReadCloser.Close()
	body.cancel()
	return err
}

func makeReplayable(req *http.Request) (*http.Request, func() (*http.Request, error), error) {
	first := req.Clone(req.Context())
	if req.Body == nil {
		return first, func() (*http.Request, error) {
			return req.Clone(req.Context()), nil
		}, nil
	}
	if req.GetBody != nil {
		first.Body = req.Body
		return first, func() (*http.Request, error) {
			body, err := req.GetBody()
			if err != nil {
				return nil, err
			}
			retry := req.Clone(req.Context())
			retry.Body = body
			return retry, nil
		}, nil
	}

	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, nil, fmt.Errorf("buffer request body for session retry: %w", err)
	}
	if err := req.Body.Close(); err != nil {
		return nil, nil, fmt.Errorf("close request body before session retry: %w", err)
	}
	first.Body = io.NopCloser(bytes.NewReader(body))
	return first, func() (*http.Request, error) {
		retry := req.Clone(req.Context())
		retry.Body = io.NopCloser(bytes.NewReader(body))
		return retry, nil
	}, nil
}

func setSessionCookies(req *http.Request, credentials SessionCredentials) {
	req.Header.Del("Cookie")
	cookie := "d=" + credentials.Cookie
	if credentials.DBDCookie != "" {
		cookie += "; dbd=" + credentials.DBDCookie
	}
	req.Header.Set("Cookie", cookie)
}

func isSlackHost(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	return host == "slack.com" || strings.HasSuffix(host, ".slack.com")
}

func closeResponse(response *http.Response) {
	if response == nil || response.Body == nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
	_ = response.Body.Close()
}
