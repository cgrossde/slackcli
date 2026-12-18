package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/charmbracelet/x/term"

	"github.com/cgrossde/slackcli/internal/install"
)

// setupInstall is the Windows-only first setup step: copy the running
// slackcli.exe into a stable folder and put that folder on the user PATH.
// macOS installs through Homebrew.
func setupInstall(ctx context.Context, out io.Writer, installDir string) error {
	dirs := install.DefaultDirs()
	confirm := func(dir string) bool {
		if !term.IsTerminal(os.Stdin.Fd()) {
			return false
		}
		return setupPromptYesNo(out, "Install slackcli to "+dir+" and add it to your PATH? [Y/n]: ", true)
	}
	if installDir != "" {
		dir, err := filepath.Abs(installDir)
		if err != nil {
			return fmt.Errorf("--install-dir: %w — pass an absolute folder path", err)
		}
		dirs = []string{dir}
		confirm = func(string) bool { return true }
	}

	result, err := install.Run(ctx, install.Options{Dirs: dirs, Confirm: confirm, Log: out})
	if errors.Is(err, install.ErrBlocked) {
		return fmt.Errorf("%w — SAP endpoint protection blocks unsigned programs outside C:\\SAPDevelop unless your PC is in the Developers group: file an IT ticket for KB0659227 (assignment group \"SAPIT CS Advanced - Secure Services (Client Protection)\"), then run: slackcli setup (or skip this step: slackcli setup --no-install)", err)
	}
	if err != nil {
		return err
	}
	switch {
	case result.Declined:
		fmt.Fprintf(out, "Not installed — run: slackcli setup --install-dir %q\n", result.Dir)
	case result.PathAdded:
		fmt.Fprintf(out, "✓ installed at %s; added %s to your user PATH — open a new terminal and restart your AI agent, then run: slackcli\n", result.Path, result.Dir)
	default:
		fmt.Fprintf(out, "✓ installed at %s (already on PATH)\n", result.Path)
	}
	return nil
}
