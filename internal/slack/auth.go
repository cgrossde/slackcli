// Package slack — auth.go implements auth.test via slack-go.
package slack

import (
	"errors"

	slackgo "github.com/slack-go/slack"
)

// AuthTestResult is the result of an auth.test call.
type AuthTestResult struct {
	OK           bool
	URL          string
	Team         string
	User         string
	TeamID       string
	UserID       string
	EnterpriseID string
	// Error is populated when OK is false.
	Error string
}

// AuthTest calls auth.test and returns the result.
// Returns a non-nil error only on transport or parse failure.
// When Slack answers but rejects the credentials — an ok=false body such as
// "invalid_auth", or an HTTP error status such as 403 — AuthTestResult.OK is
// false and AuthTestResult.Error contains the reason. Callers can therefore
// tell "Slack refused these credentials" from "Slack could not be reached".
func (c *Client) AuthTest() (AuthTestResult, error) {
	resp, err := c.api.AuthTest()
	if err != nil {
		if !isSlackRejection(err) {
			return AuthTestResult{}, err
		}
		return AuthTestResult{OK: false, Error: err.Error()}, nil
	}
	return AuthTestResult{
		OK:           true,
		URL:          resp.URL,
		Team:         resp.Team,
		User:         resp.User,
		TeamID:       resp.TeamID,
		UserID:       resp.UserID,
		EnterpriseID: resp.EnterpriseID,
	}, nil
}

// isSlackRejection reports whether err is Slack's own answer rather than a
// failure to reach Slack or read its response.
func isSlackRejection(err error) bool {
	var apiErr slackgo.SlackErrorResponse
	var statusErr slackgo.StatusCodeError
	return errors.As(err, &apiErr) || errors.As(err, &statusErr)
}
