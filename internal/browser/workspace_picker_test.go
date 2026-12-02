package browser

import "testing"

const orgURL = "https://sap.enterprise.slack.com/"
const directory = "https://sap.enterprise.slack.com/"

// drive feeds the same URL to the picker until it acts, and returns the
// action and how many polls it took.
func drive(t *testing.T, p *workspacePicker, currentURL string) (pickerAction, int) {
	t.Helper()
	for polls := 1; polls <= 10; polls++ {
		if action := p.next(currentURL); action.kind != pickerWait {
			return action, polls
		}
	}
	return pickerAction{kind: pickerWait}, 10
}

func TestWorkspacePickerPrefersPreviousWorkspace(t *testing.T) {
	p := newWorkspacePicker(orgURL, "T012AB3CD")

	action, polls := drive(t, p, directory)
	if action.kind != pickerNavigate || action.url != "https://app.slack.com/client/T012AB3CD" || polls != directoryGracePolls {
		t.Fatalf("first action = %+v after %d polls, want previous workspace after %d", action, polls, directoryGracePolls)
	}
	action, polls = drive(t, p, "https://app.slack.com/client/T012AB3CD")
	if action.url != "https://app.slack.com/client" || polls != workspaceBootPolls {
		t.Fatalf("second action = %+v after %d polls, want last-used workspace after %d", action, polls, workspaceBootPolls)
	}
	action, _ = drive(t, p, "https://app.slack.com/client")
	if action.url != orgURL {
		t.Fatalf("third action = %+v, want back to the directory", action)
	}
	action, polls = drive(t, p, directory)
	if action.kind != pickerOpenFromDirectory || polls != directoryGracePolls {
		t.Fatalf("fourth action = %+v after %d polls, want open from directory", action, polls)
	}
	if action, _ = drive(t, p, directory); action.kind != pickerWait {
		t.Fatalf("picker acted after its last step: %+v", action)
	}
}

func TestWorkspacePickerWithoutSavedTeamStartsWithLastUsed(t *testing.T) {
	p := newWorkspacePicker(orgURL, "")
	action, polls := drive(t, p, directory)
	if action.url != "https://app.slack.com/client" || polls != directoryGracePolls {
		t.Fatalf("first action = %+v after %d polls, want last-used workspace", action, polls)
	}
}

func TestWorkspacePickerIgnoresMalformedTeamID(t *testing.T) {
	p := newWorkspacePicker(orgURL, "E0123ABCD") // an Enterprise ID, not a workspace
	if action, _ := drive(t, p, directory); action.url != "https://app.slack.com/client" {
		t.Fatalf("first action = %+v, want malformed team ID skipped", action)
	}
}

func TestWorkspacePickerNeverInterruptsSignIn(t *testing.T) {
	p := newWorkspacePicker(orgURL, "T012AB3CD")
	for _, u := range []string{
		"https://sap.enterprise.slack.com/sso/saml/start",
		"https://accounts.sap.com/saml2/idp/sso",
		"https://sap.enterprise.slack.com/signin",
		"about:blank",
	} {
		for i := 0; i < 5; i++ {
			if action := p.next(u); action.kind != pickerWait {
				t.Fatalf("picker acted on %s: %+v", u, action)
			}
		}
	}
	// Time spent signing in does not count toward the directory's wait.
	if _, polls := drive(t, p, directory); polls != directoryGracePolls {
		t.Fatalf("polls on directory = %d, want a fresh %d", polls, directoryGracePolls)
	}
}

func TestWorkspacePickerWaitsForOrganizationHost(t *testing.T) {
	// A plain workspace redirects into the web client by itself.
	p := newWorkspacePicker("https://acme.slack.com/", "")
	for i := 0; i < 10; i++ {
		if action := p.next("https://acme-landing.slack.com/"); action.kind != pickerWait {
			t.Fatalf("picker acted before reaching the organization host: %+v", action)
		}
	}
}
