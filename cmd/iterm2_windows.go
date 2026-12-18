//go:build windows

package cmd

// Windows terminals do not expose the iTerm2 pixel-width ioctl used by Unix
// terminals, so image rendering falls back to automatic terminal sizing.
func termPixelWidth() (pxWidth, cols int, ok bool) {
	return 0, 0, false
}
