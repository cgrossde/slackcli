//go:build !windows

package cmd

import (
	"io"
	"os"
)

// openTTY opens the controlling terminal. It fails when the process has none.
func openTTY() (in io.Reader, out io.Writer, closeTTY func(), err error) {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return nil, nil, nil, err
	}
	return tty, tty, func() { _ = tty.Close() }, nil
}
