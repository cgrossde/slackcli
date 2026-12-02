package browser

import (
	"net/url"
	"regexp"
	"strings"
)

// Polls the picker waits before each step: the directory gets time to render,
// and an opened workspace gets time to boot and write its token.
const (
	directoryGracePolls = 2
	workspaceBootPolls  = 3
)

type pickerActionKind int

const (
	pickerWait pickerActionKind = iota
	pickerNavigate
	pickerOpenFromDirectory
)

type pickerAction struct {
	kind pickerActionKind
	url  string
	wait int // polls to wait before taking this step
}

// workspacePicker gets an Enterprise login from the Workspace Directory into
// a workspace, because only an open workspace writes the xoxc token.
//
// After sign-in, an Enterprise organization URL shows the Workspace Directory.
// The picker then tries, in order, giving each step time to load:
//
//  1. app.slack.com/client/<team>: the workspace used before (saved team ID);
//  2. app.slack.com/client: Slack reopens the profile's last workspace;
//  3. back to the directory, then the first workspace listed there.
//
// It never acts while the tab is on a sign-in, SSO, or non-Slack page, so it
// cannot interrupt the user while they authenticate.
type workspacePicker struct {
	orgHost string
	steps   []pickerAction
	started bool
	polls   int
}

func newWorkspacePicker(orgURL, teamID string) *workspacePicker {
	p := &workspacePicker{}
	if u, err := url.Parse(orgURL); err == nil {
		p.orgHost = u.Host
	}
	// The first step waits for the directory to render; every later step
	// waits for the page the previous step opened.
	if isTeamID(teamID) {
		p.steps = append(p.steps, pickerAction{kind: pickerNavigate, url: "https://app.slack.com/client/" + teamID, wait: directoryGracePolls})
	}
	firstWait := directoryGracePolls
	if len(p.steps) > 0 {
		firstWait = workspaceBootPolls
	}
	p.steps = append(p.steps,
		pickerAction{kind: pickerNavigate, url: "https://app.slack.com/client", wait: firstWait},
		pickerAction{kind: pickerNavigate, url: orgURL, wait: workspaceBootPolls},
		pickerAction{kind: pickerOpenFromDirectory, wait: directoryGracePolls},
	)
	return p
}

// next is called once per poll while the session cookie exists but no token
// has been found. currentURL is the watched tab's location.
func (p *workspacePicker) next(currentURL string) pickerAction {
	if len(p.steps) == 0 || awaitingUser(currentURL) {
		p.polls = 0
		return pickerAction{kind: pickerWait}
	}
	// Nothing happens until the tab has reached the organization's directory:
	// a plain workspace URL redirects straight into the web client instead.
	if !p.started && !onHost(currentURL, p.orgHost) {
		return pickerAction{kind: pickerWait}
	}
	p.started = true
	p.polls++
	if p.polls < p.steps[0].wait {
		return pickerAction{kind: pickerWait}
	}
	p.polls = 0
	action := p.steps[0]
	p.steps = p.steps[1:]
	return action
}

var teamIDRE = regexp.MustCompile(`^T[A-Z0-9]{6,}$`)

func isTeamID(id string) bool {
	return teamIDRE.MatchString(id)
}

// awaitingUser reports whether the tab is somewhere the user is still acting:
// an identity provider, a blank tab, or a Slack sign-in page.
func awaitingUser(rawURL string) bool {
	if !isSlackPageURL(rawURL) {
		return true
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return true
	}
	path := strings.ToLower(u.Path)
	for _, marker := range []string{"signin", "sign_in", "sso", "login", "checkcookie"} {
		if strings.Contains(path, marker) {
			return true
		}
	}
	return false
}
