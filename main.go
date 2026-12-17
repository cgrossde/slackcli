package main

import (
	_ "embed"

	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/cgrossde/slackcli/cmd"
	"github.com/cgrossde/slackcli/internal/browser"
	"github.com/cgrossde/slackcli/internal/keychain"
	"github.com/cgrossde/slackcli/internal/output"
	"github.com/cgrossde/slackcli/internal/session"
	"github.com/cgrossde/slackcli/internal/slack"
)

//go:embed .claude/skills/slackcli/SKILL.md
var skillMD []byte

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		if errors.Is(err, context.Canceled) {
			os.Exit(130)
		}
		os.Exit(1)
	}
}

// run is the testable entry point. stdout receives presenter-formatted output;
// stderr receives progress messages and slog output.
// Any error returned by Cobra (flag errors, unknown commands) is formatted
// through the presenter so the caller always gets a [exit:N | Xms] footer.
// cmd.ErrAlreadyPresented is returned by RunE implementations that have already
// written formatted output; run() exits non-zero without a second presenter block.

func run(args []string, stdout, stderr io.Writer) error {
	logLevel := slog.LevelInfo
	if os.Getenv("SLACKCLI_DEBUG") != "" {
		logLevel = slog.LevelDebug
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{
		Level: logLevel,
	})))

	// The send key is read exactly once and removed from the environment so
	// no child process (browser, security CLI, open) inherits it. Only send
	// and react receive it.
	sendKey := os.Getenv("SLACKCLI_SEND_KEY")
	_ = os.Unsetenv("SLACKCLI_SEND_KEY")

	start := time.Now()
	root := buildRoot(stdout, stderr, sendKey)
	root.SetArgs(args)
	err := root.Execute()
	if err == nil {
		return nil
	}
	// cmd.ErrAlreadyPresented means a RunE already wrote the formatted output.
	// Exit non-zero without a second presenter block.
	if errors.Is(err, cmd.ErrAlreadyPresented) {
		return err
	}
	// context.Canceled means Ctrl+C — propagate as-is so main() can exit 130.
	if errors.Is(err, context.Canceled) {
		return err
	}
	// All other errors (missing required flags, unknown commands, etc.) go
	// through the presenter so the output is always structured.
	// Include the relevant command's usage so the agent knows what to supply.
	usageStr := ""
	if found, _, findErr := root.Find(args); findErr == nil && found != nil {
		usageStr = found.UsageString()
	}
	output.Print(stdout, stderr, output.Result{
		Stdout:   usageStr,
		Stderr:   err.Error(),
		ExitCode: 1,
		Elapsed:  time.Since(start),
	})
	return nil
}

// buildRoot constructs the full Cobra command tree and returns the root command.
// stdout/stderr are the injected writers so every command's output is testable.
// sendKey is the caller's SLACKCLI_SEND_KEY value, passed only to send and react.
func buildRoot(stdout, stderr io.Writer, sendKey string) *cobra.Command {
	root := &cobra.Command{
		Use:           "slackcli",
		Short:         "Interact with Slack using browser-extracted credentials",
		SilenceUsage:  true, // don't dump usage on every RunE error
		SilenceErrors: true, // we handle error printing ourselves via the presenter
		// Args replicates cobra's default legacyArgs behaviour (reject unknown
		// subcommands on root) but carves out an exception for the __complete
		// request so root-level TAB completion works without a ValidArgsFunction.
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 && args[0] == cobra.ShellCompRequestCmd {
				return nil
			}
			if cmd.HasParent() || !cmd.HasSubCommands() || len(args) == 0 {
				return nil
			}
			return fmt.Errorf("unknown command %q for %q%s", args[0], cmd.CommandPath(), cmd.SuggestionsFor(args[0]))
		},
	}
	root.SetOut(stdout)
	root.SetErr(stderr)

	// Help template: Usage+Flags first, then Long description.
	// Cobra's default puts Long first, which buries the flags for an LLM caller.
	root.SetHelpTemplate("{{if or .Runnable .HasSubCommands}}{{.UsageString}}{{end}}" +
		"{{with (or .Long .Short)}}{{if not (or $.Runnable $.HasSubCommands)}}{{. | trimTrailingWhitespaces}}\n\n{{else}}" +
		"\n{{. | trimTrailingWhitespaces}}\n{{end}}{{end}}")

	root.AddGroup(&cobra.Group{ID: "main", Title: "Commands:"})

	authCmd := cmd.NewAuthCmd(
		makeLoginRunE(stdout, stderr),
		makeLoginRunE(stdout, stderr),
		isTerminal(stdout),
	)

	// Wrap non-browser subcommands with the Layer 2 presenter.
	// login/reauth apply the presenter inline; skip them here.
	skipPresenter := map[string]bool{"login": true, "reauth": true}
	for _, sub := range authCmd.Commands() {
		if !skipPresenter[sub.Name()] {
			WrapWithPresenter(sub, stdout, stderr)
		}
	}

	authCmd.GroupID = "main"
	root.AddCommand(authCmd)

	readCmd := cmd.NewReadCmd()
	WrapWithPresenter(readCmd, stdout, stderr)
	readCmd.GroupID = "main"
	root.AddCommand(readCmd)

	searchCmd := cmd.NewSearchCmd()
	WrapWithPresenter(searchCmd, stdout, stderr)
	searchCmd.GroupID = "main"
	root.AddCommand(searchCmd)

	activityCmd := cmd.NewActivityCmd()
	WrapWithPresenter(activityCmd, stdout, stderr)
	activityCmd.GroupID = "main"
	root.AddCommand(activityCmd)

	historyCmd := cmd.NewHistoryCmd()
	WrapWithPresenter(historyCmd, stdout, stderr)
	historyCmd.GroupID = "main"
	root.AddCommand(historyCmd)

	sendCmd := cmd.NewSendCmd(sendKey)
	WrapWithPresenter(sendCmd, stdout, stderr)
	sendCmd.GroupID = "main"
	root.AddCommand(sendCmd)

	reactCmd := cmd.NewReactCmd(sendKey)
	WrapWithPresenter(reactCmd, stdout, stderr)
	reactCmd.GroupID = "main"
	root.AddCommand(reactCmd)

	deleteCmd := cmd.NewDeleteCmd()
	WrapWithPresenter(deleteCmd, stdout, stderr)
	deleteCmd.GroupID = "main"
	root.AddCommand(deleteCmd)

	forwardCmd := cmd.NewForwardCmd()
	WrapWithPresenter(forwardCmd, stdout, stderr)
	forwardCmd.GroupID = "main"
	root.AddCommand(forwardCmd)

	liveCmd := cmd.NewLiveCmd(makeLiveRunE(stdout, stderr))
	// Wrap the types subcommand; the live command itself uses inline presenter.
	for _, sub := range liveCmd.Commands() {
		WrapWithPresenter(sub, stdout, stderr)
	}
	liveCmd.GroupID = "main"
	root.AddCommand(liveCmd)

	snippetCmd := cmd.NewSnippetCmd()
	// Wrap all three subcommands (create, delete, types) with the presenter.
	for _, sub := range snippetCmd.Commands() {
		WrapWithPresenter(sub, stdout, stderr)
	}
	snippetCmd.GroupID = "main"
	root.AddCommand(snippetCmd)

	chatsCmd := cmd.NewChatsCmd()
	WrapWithPresenter(chatsCmd, stdout, stderr)
	chatsCmd.GroupID = "main"
	root.AddCommand(chatsCmd)

	emojiCmd := cmd.NewEmojiCmd()
	WrapWithPresenter(emojiCmd, stdout, stderr)
	emojiCmd.GroupID = "main"
	root.AddCommand(emojiCmd)

	openCmd := cmd.NewOpenCmd()
	WrapWithPresenter(openCmd, stdout, stderr)
	openCmd.GroupID = "main"
	root.AddCommand(openCmd)

	setupCmd := cmd.NewSetupCmd(stdout, makeSetupLoginFunc(stdout), skillMD)
	setupCmd.GroupID = "main"
	root.AddCommand(setupCmd)

	// version — print build version.
	versionCmd := cmd.NewVersionCmd()
	WrapWithPresenter(versionCmd, stdout, stderr)
	versionCmd.GroupID = "main"
	root.AddCommand(versionCmd)

	return root
}

// ---------------------------------------------------------------------------
// Layer 1 → Layer 2 bridge for auth login / reauth
//
// These commands need OS signals and CDP, so their RunE is built here
// rather than in cmd/. The presenter is applied inline because timing starts
// before the browser opens.

type browserLoginClient interface {
	AuthTest() (slack.AuthTestResult, error)
	GridWorkspaces(context.Context, string) ([]slack.GridWorkspace, error)
	TeamID(context.Context, string) (string, error)
}

// validateAndSaveBrowserCredentials saves freshly extracted browser credentials
// unless Slack rejects them. When Slack cannot be reached at all, the
// credentials are saved unvalidated — they came from a signed-in browser, and
// discarding them would force the user through the whole login again — and the
// returned warning says so.
// previousTeamID returns the workspace team ID saved by the last login for
// workspace, so a new login can reopen that workspace. It returns "" when
// nothing usable is saved.
func previousTeamID(workspace string) string {
	host, err := browser.WorkspaceHost(workspace)
	if err != nil {
		return ""
	}
	entry, err := keychain.Load(host)
	if err != nil {
		return ""
	}
	return entry.TeamID
}

func validateAndSaveBrowserCredentials(
	ctx context.Context,
	creds browser.Credentials,
	client browserLoginClient,
	save func(keychain.Entry) error,
) (keychain.Entry, string, error) {
	entry := keychain.Entry{
		Workspace:       creds.Workspace,
		Token:           creds.Token,
		Cookie:          creds.Cookie,
		DBDCookie:       creds.DBDCookie.Value,
		DBDCookieDomain: creds.DBDCookie.Domain,
		DBDCookiePath:   creds.DBDCookie.Path,
	}
	if !creds.DBDCookie.ExpiresAt.IsZero() {
		expiresAt := creds.DBDCookie.ExpiresAt
		entry.DBDCookieExpiresAt = &expiresAt
	}

	auth, err := client.AuthTest()
	if err != nil {
		if saveErr := save(entry); saveErr != nil {
			return keychain.Entry{}, "", fmt.Errorf("saving credentials: %w", saveErr)
		}
		warning := fmt.Sprintf(
			"Warning: could not reach Slack to validate the credentials (%v); saved them unvalidated.\nRun: slackcli auth status --workspace %s",
			err, creds.Workspace,
		)
		return entry, warning, nil
	}
	if !auth.OK {
		reason := auth.Error
		if reason == "" {
			reason = "unknown authentication failure"
		}
		return keychain.Entry{}, "", fmt.Errorf("Slack rejected browser credentials: %s", reason)
	}
	entry.EnterpriseID = auth.EnterpriseID

	if auth.EnterpriseID != "" {
		if grids, gridErr := client.GridWorkspaces(ctx, creds.Workspace); gridErr == nil {
			entry.GridWorkspaces = make([]string, len(grids))
			for i, grid := range grids {
				entry.GridWorkspaces[i] = grid.Domain + ".slack.com"
			}
		}
	}
	if teamID, teamErr := client.TeamID(ctx, creds.Workspace); teamErr == nil {
		entry.TeamID = teamID
	} else {
		// client.userBoot cannot match an Enterprise organization host to one
		// of its workspaces. auth.test names the workspace the token belongs
		// to, which is the one the next login should reopen.
		entry.TeamID = auth.TeamID
	}

	if err := save(entry); err != nil {
		return keychain.Entry{}, "", fmt.Errorf("saving credentials: %w", err)
	}
	return entry, "", nil
}

// loginStore is the Keychain surface retireSameOrganization needs; tests
// substitute an in-memory fake.
type loginStore interface {
	List() ([]keychain.Entry, []string, error)
	Delete(string) error
	GetDefault() (string, error)
	SetDefault(string) error
}

type keychainLoginStore struct{}

func (keychainLoginStore) List() ([]keychain.Entry, []string, error) { return keychain.List() }
func (keychainLoginStore) Delete(ws string) error                    { return keychain.Delete(ws) }
func (keychainLoginStore) GetDefault() (string, error)               { return keychain.GetDefault() }
func (keychainLoginStore) SetDefault(ws string) error                { return keychain.SetDefault(ws) }

// retireSameOrganization removes every other saved entry of saved's Enterprise
// organization. One browser session covers the whole organization, so a fresh
// login supersedes them; keeping them leaves tokens Slack may already reject,
// and the resolver could pick one for a sibling workspace. A removed default
// moves to saved. Failures are reported in the returned notice, never fatal:
// the new credentials are already saved.
func retireSameOrganization(saved keychain.Entry, store loginStore) string {
	if saved.EnterpriseID == "" {
		return ""
	}
	entries, _, err := store.List()
	if err != nil {
		return fmt.Sprintf("Warning: could not check for older credentials of the same organization: %v", err)
	}
	def, _ := store.GetDefault()
	var notices []string
	for _, entry := range entries {
		if entry.Workspace == saved.Workspace || entry.EnterpriseID != saved.EnterpriseID {
			continue
		}
		if err := store.Delete(entry.Workspace); err != nil {
			notices = append(notices, fmt.Sprintf(
				"Warning: could not remove superseded credentials for %q: %v\nRun: slackcli auth logout --workspace %s",
				entry.Workspace, err, entry.Workspace,
			))
			continue
		}
		notices = append(notices, fmt.Sprintf("Removed superseded credentials for %q (same Enterprise organization).", entry.Workspace))
		if entry.Workspace == def {
			if err := store.SetDefault(saved.Workspace); err != nil {
				notices = append(notices, fmt.Sprintf("Warning: could not make %q the default workspace: %v", saved.Workspace, err))
			}
		}
	}
	return strings.Join(notices, "\n")
}

func makeLoginRunE(stdout, stderr io.Writer) func(*cobra.Command, []string) error {
	return func(c *cobra.Command, _ []string) error {
		workspace, _ := c.Flags().GetString("workspace")

		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()

		go func() {
			<-ctx.Done()
			stop() // second Ctrl+C kills immediately
			time.Sleep(3 * time.Second)
			os.Exit(130)
		}()

		start := time.Now()
		slog.Info("opening browser", "workspace", workspace)

		creds, err := browser.Extract(ctx, workspace, browser.Options{TeamID: previousTeamID(workspace)})
		elapsed := time.Since(start)

		if err != nil {
			output.Print(stdout, stderr, output.Result{
				Stderr:   err.Error(),
				ExitCode: 1,
				Elapsed:  elapsed,
			})
			return cmd.ErrAlreadyPresented
		}

		slackClient := slack.NewClient(creds.Token, creds.Cookie, creds.DBDCookie.Value)
		saved, warning, saveErr := validateAndSaveBrowserCredentials(ctx, creds, slackClient, keychain.Save)
		if saveErr != nil {
			output.Print(stdout, stderr, output.Result{
				Stderr:   saveErr.Error(),
				ExitCode: 1,
				Elapsed:  elapsed,
			})
			return cmd.ErrAlreadyPresented
		}

		msg := fmt.Sprintf("Credentials saved to Keychain for workspace %q\n", creds.Workspace)
		for _, notice := range []string{warning, retireSameOrganization(saved, keychainLoginStore{})} {
			if notice != "" {
				msg += notice + "\n"
			}
		}
		fmt.Fprint(stdout, output.Format(output.Result{
			Stdout:  msg,
			Elapsed: elapsed,
		}))
		return nil
	}
}

// makeSetupLoginFunc returns a cmd.LoginFunc for use by the setup wizard.
// It runs the same browser-extraction flow as makeLoginRunE but writes
// progress directly to stdout and returns a plain error (no presenter footer).
func makeSetupLoginFunc(stdout io.Writer) cmd.LoginFunc {
	return func(ctx context.Context, workspace string) error {
		creds, err := browser.Extract(ctx, workspace, browser.Options{TeamID: previousTeamID(workspace)})
		if err != nil {
			return err
		}
		slackClient := slack.NewClient(creds.Token, creds.Cookie, creds.DBDCookie.Value)
		saved, warning, saveErr := validateAndSaveBrowserCredentials(ctx, creds, slackClient, keychain.Save)
		if saveErr != nil {
			return saveErr
		}
		fmt.Fprintf(stdout, "✓ Credentials saved for workspace %q\n", creds.Workspace)
		for _, notice := range []string{warning, retireSameOrganization(saved, keychainLoginStore{})} {
			if notice != "" {
				fmt.Fprintln(stdout, notice)
			}
		}
		return nil
	}
}

// ---------------------------------------------------------------------------
// Layer 1 → Layer 2 bridge for non-browser commands
//
// Cobra's Execute() calls RunE, which writes raw output to cmd.OutOrStdout().
// We capture that output with a bytes.Buffer, measure elapsed time, and apply
// the presenter — but only for commands that go through this path.
//
// For login/reauth the presenter is applied inline (above) because timing
// wraps the browser session.
//
// For status/logout the RunE in cmd/auth.go writes to c.OutOrStdout(), which
// we pre-wire to a capturing buffer below via PersistentPreRun/PersistentPostRun
// on the auth command group.
// ---------------------------------------------------------------------------

// WrapWithPresenter wraps a *cobra.Command's RunE so its output passes through
// the Layer 2 presenter. Call this on leaf commands that should have the footer.
//
// The stdout redirect (c.SetOut) is applied lazily inside RunE — not at setup
// time — so that cobra's __complete command can write flag/subcommand completions
// to the real stdout unobstructed.
func WrapWithPresenter(c *cobra.Command, finalOut io.Writer, finalErr io.Writer) {
	original := c.RunE
	if original == nil {
		return
	}

	c.RunE = func(rc *cobra.Command, args []string) error {
		// Redirect stdout to buf for this invocation only.
		var buf bytes.Buffer
		rc.SetOut(&buf)

		// Cobra's --help handler writes to c.OutOrStdout(). Since we've redirected
		// that to buf, override HelpFunc to write directly to finalOut instead.
		defaultHelp := rc.HelpFunc()
		rc.SetHelpFunc(func(hc *cobra.Command, hargs []string) {
			hc.SetOut(finalOut)
			defaultHelp(hc, hargs)
			hc.SetOut(&buf)
		})

		// Renewal notices go straight to stderr while the command runs; its
		// stdout is buffered until the end. --json keeps stderr for errors only.
		if jsonMode, _ := rc.Flags().GetBool("json"); !jsonMode {
			session.SetProgressWriter(finalErr)
			defer session.SetProgressWriter(nil)
		}

		start := time.Now()
		err := original(rc, args)
		elapsed := time.Since(start)

		// JSON mode: bypass the presenter entirely.
		// NDJSON consumers use exit code for errors; the footer would corrupt the stream.
		if jsonMode, _ := rc.Flags().GetBool("json"); jsonMode {
			if buf.Len() > 0 {
				fmt.Fprint(finalOut, buf.String())
			}
			if err != nil {
				fmt.Fprintln(rc.ErrOrStderr(), withAuthHint(err.Error(), rc))
				return cmd.ErrAlreadyPresented
			}
			return nil
		}

		exitCode := 0
		stderrStr := ""
		if err != nil {
			exitCode = 1
			stderrStr = withAuthHint(err.Error(), rc)
			// Print help before the error so the caller knows what to supply.
			// HelpFunc writes directly to finalOut (see SetHelpFunc above).
			rc.HelpFunc()(rc, args)
			fmt.Fprintln(finalOut)
		}

		output.Print(finalOut, finalErr, output.Result{
			Stdout:   buf.String(),
			Stderr:   stderrStr,
			ExitCode: exitCode,
			Elapsed:  elapsed,
		})

		// Return ErrAlreadyPresented: we've written the formatted output and
		// need run() to exit non-zero, but without writing a second presenter block.
		if err != nil {
			return cmd.ErrAlreadyPresented
		}
		return nil
	}
}

// sessionFailureCodes are Slack Web API error codes meaning the saved browser
// session itself is no longer accepted, so only interactive login can help.
var sessionFailureCodes = []string{"invalid_auth", "not_authed", "token_revoked", "token_expired", "account_inactive"}

// withAuthHint appends reauth guidance to an error message that reports a
// rejected Slack session and does not already carry a recovery command.
func withAuthHint(message string, c *cobra.Command) string {
	if !isSessionFailure(message) {
		return message
	}
	workspace, _ := c.Flags().GetString("workspace")
	if workspace == "" {
		if resolved, err := keychain.ResolveDefault(); err == nil {
			workspace = resolved
		}
	}
	return message + "\n" + reauthHint(workspace)
}

func isSessionFailure(message string) bool {
	if strings.Contains(message, "auth reauth") || strings.Contains(message, "auth login") {
		return false
	}
	for _, code := range sessionFailureCodes {
		if strings.Contains(message, code) {
			return true
		}
	}
	return false
}

func reauthHint(workspace string) string {
	if workspace == "" {
		return "Slack no longer accepts the saved session. Run: slackcli auth reauth --workspace <workspace> (see: slackcli auth status)"
	}
	return fmt.Sprintf("Slack no longer accepts the saved session. Run: slackcli auth reauth --workspace %s", workspace)
}

// ---------------------------------------------------------------------------
// Layer 1 → Layer 2 bridge for live
//
// The live command streams events directly to stdout without buffering, so it
// cannot use WrapWithPresenter.  The presenter footer is emitted once on exit
// (or on fatal error), exactly like makeLoginRunE.
//
// Reconnection: on WebSocket disconnect we retry up to 3 times with
// exponential backoff (1 s, 3 s, 9 s) before giving up.
// ---------------------------------------------------------------------------

func makeLiveRunE(stdout, stderr io.Writer) func(*cobra.Command, []string) error {
	return func(c *cobra.Command, _ []string) error {
		workspace, _ := c.Flags().GetString("workspace")
		channels, _ := c.Flags().GetStringArray("channel")
		fromUser, _ := c.Flags().GetString("from")
		types, _ := c.Flags().GetStringArray("type")
		jsonMode, _ := c.Flags().GetBool("json")
		mentionMode, _ := c.Flags().GetBool("mention")
		if !jsonMode {
			session.SetProgressWriter(stderr)
			defer session.SetProgressWriter(nil)
		}

		if workspace == "" {
			var wsErr error
			workspace, wsErr = keychain.ResolveDefault()
			if wsErr != nil {
				output.Print(stdout, stderr, output.Result{
					Stderr:   fmt.Sprintf("%v\nRun: slackcli auth default --workspace <name>", wsErr),
					ExitCode: 1,
					Elapsed:  0,
				})
				return cmd.ErrAlreadyPresented
			}
		} else {
			workspace = cmd.CanonicalDomain(workspace)
		}

		entry, err := keychain.Load(workspace)
		if err != nil {
			output.Print(stdout, stderr, output.Result{
				Stderr:   fmt.Sprintf("credentials not found for %s — run: slackcli auth login --workspace %s\ndetail: %v", workspace, workspace, err),
				ExitCode: 1,
				Elapsed:  0,
			})
			return cmd.ErrAlreadyPresented
		}

		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()

		go func() {
			<-ctx.Done()
			stop() // second Ctrl+C kills immediately
			time.Sleep(3 * time.Second)
			os.Exit(130)
		}()

		slackClient := session.NewClient(entry)

		// Fetch gateway server once; reuse on reconnect.
		gatewayServer, err := slackClient.GatewayServer(ctx, workspace)
		if err != nil {
			output.Print(stdout, stderr, output.Result{
				Stderr:   fmt.Sprintf("obtaining gateway server: %v", err),
				ExitCode: 1,
				Elapsed:  0,
			})
			return cmd.ErrAlreadyPresented
		}

		filter := cmd.LiveFilter{
			Channels: channels,
			FromUser: fromUser,
			Types:    types,
		}

		// --mention: resolve our own user ID via auth.test so we can filter
		// on events that contain <@OURUID> in the text.
		if mentionMode {
			authResult, authErr := slackClient.AuthTest()
			if authErr != nil || !authResult.OK {
				detail := ""
				if authErr != nil {
					detail = authErr.Error()
				} else {
					detail = authResult.Error
				}
				output.Print(stdout, stderr, output.Result{
					Stderr:   fmt.Sprintf("auth.test failed (required for --mention): %s", detail),
					ExitCode: 1,
					Elapsed:  0,
				})
				return cmd.ErrAlreadyPresented
			}
			filter.SelfUserID = authResult.UserID
			selfID := authResult.UserID
			filter.IsThreadParticipant = func(channelID, threadTs string) bool {
				root, err := slackClient.GetMessage(channelID, threadTs)
				if err != nil {
					// Fail open: can't fetch → assume not a participant.
					slog.Warn("could not fetch thread root for mention filter", "channel", channelID, "ts", threadTs, "err", err)
					return false
				}
				for _, u := range root.ReplyUsers {
					if u == selfID {
						return true
					}
				}
				return false
			}
		}

		// User cache and channel names are populated lazily; nil is safe for
		// FormatEvent (falls back to raw IDs).
		userCache, ucErr := slack.NewUserCache(workspace, slackClient)
		if ucErr != nil {
			slog.Warn("could not load user cache", "err", ucErr)
			userCache = nil
		}

		// chanNames maps channel ID → name (without #). Populated on first
		// sight of each channel ID so --channel name filtering works without
		// a bulk conversations.list call at startup.
		chanNames := make(map[string]string)

		start := time.Now()

		const maxRetries = 3
		backoff := time.Second
		attempt := 0

		var streamErr error
	retry:
		for attempt <= maxRetries {
			if attempt > 0 {
				fmt.Fprintf(stderr, "reconnecting (attempt %d/%d)...\n", attempt, maxRetries)
				select {
				case <-ctx.Done():
					streamErr = ctx.Err()
					break retry
				case <-time.After(backoff):
				}
				backoff *= 3
			}

			ws, dialErr := slackClient.DialWebSocket(ctx, gatewayServer)
			if dialErr != nil {
				slog.Warn("websocket dial failed", "attempt", attempt, "err", dialErr)
				attempt++
				continue
			}

			for {
				e, readErr := ws.ReadEvent(ctx)
				if readErr != nil {
					_ = ws.Close()
					if readErr == context.Canceled || readErr == context.DeadlineExceeded {
						streamErr = nil // clean exit via signal
						break retry
					}
					slog.Warn("websocket read error", "err", readErr)
					attempt++
					continue retry
				}

				// Reset reconnect counter on a successful read.
				attempt = 0
				backoff = time.Second

				// Resolve channel name on first sight so --channel name filters work.
				if e.Channel != "" {
					if _, known := chanNames[e.Channel]; !known {
						if name, err := slackClient.GetChannelName(ctx, e.Channel); err == nil {
							chanNames[e.Channel] = name
						} else {
							chanNames[e.Channel] = "" // don't retry on error
							slog.Debug("could not resolve channel name", "id", e.Channel, "err", err)
						}
					}
				}

				if !filter.Accept(e, userCache, chanNames) {
					continue
				}

				if jsonMode {
					fmt.Fprintln(stdout, cmd.FormatEventJSON(e, userCache, chanNames))
				} else {
					fmt.Fprint(stdout, cmd.FormatEvent(e, userCache, chanNames))
					fmt.Fprintln(stdout)
				}
			}
		}

		exitCode := 0
		stderrMsg := ""
		if streamErr != nil {
			exitCode = 1
			stderrMsg = streamErr.Error()
		}
		if attempt > maxRetries {
			exitCode = 1
			stderrMsg = fmt.Sprintf("websocket disconnected after %d reconnect attempts", maxRetries)
		}

		// JSON mode: no presenter footer. Errors go to stderr; clean exit emits nothing.
		if jsonMode {
			if stderrMsg != "" {
				fmt.Fprintln(stderr, stderrMsg)
				return cmd.ErrAlreadyPresented
			}
			return nil
		}

		output.Print(stdout, stderr, output.Result{
			Stderr:   stderrMsg,
			ExitCode: exitCode,
			Elapsed:  time.Since(start),
		})
		return cmd.ErrAlreadyPresented
	}
}

// isTerminal reports whether w is a character device such as a terminal.
func isTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}
