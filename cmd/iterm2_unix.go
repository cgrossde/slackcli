//go:build aix || darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris

package cmd

import (
	"os"

	"golang.org/x/sys/unix"
)

// termPixelWidth returns terminal pixel width and columns using the controlling
// terminal opened by openTTY. It returns false when no terminal or pixel
// dimensions are available.
func termPixelWidth() (pxWidth, cols int, ok bool) {
	in, _, closeTTY, err := openTTY()
	if err != nil {
		return 0, 0, false
	}
	defer closeTTY()
	tty, ok := in.(*os.File)
	if !ok {
		return 0, 0, false
	}
	ws, err := unix.IoctlGetWinsize(int(tty.Fd()), unix.TIOCGWINSZ)
	if err != nil || ws.Col == 0 || ws.Xpixel == 0 {
		return 0, 0, false
	}
	return int(ws.Xpixel), int(ws.Col), true
}
