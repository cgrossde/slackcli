//go:build windows

package cmd

import (
	"errors"
	"io"
	"os"

	"github.com/charmbracelet/x/term"
)

// openTTY opens the console input buffer for reading and uses stderr for the
// prompt. A hidden console spawned by an agent or IDE would otherwise block
// forever on CONIN$, so prompting requires visible stderr console output.
func openTTY() (in io.Reader, out io.Writer, closeTTY func(), err error) {
	if !term.IsTerminal(os.Stderr.Fd()) {
		return nil, nil, nil, errors.New("stderr is not a console")
	}
	conin, err := os.OpenFile("CONIN$", os.O_RDWR, 0)
	if err != nil {
		return nil, nil, nil, err
	}
	return conin, os.Stderr, func() { _ = conin.Close() }, nil
}
