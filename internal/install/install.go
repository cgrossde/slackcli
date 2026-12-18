// Package install copies the running slackcli binary to a stable folder and
// puts that folder on the user's PATH. Only Windows uses it; macOS installs
// through Homebrew.
package install

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// ErrBlocked marks a copy that exists but cannot run, typically because
// endpoint protection blocks unsigned programs in that folder.
var ErrBlocked = errors.New("the installed copy cannot run")

// Options configures one installation. Self, Verify and AddToPath default to
// the running binary, `<copy> version`, and the OS user PATH.
type Options struct {
	Dirs      []string
	Confirm   func(dir string) bool
	Log       io.Writer
	Self      string
	Verify    func(ctx context.Context, path string) error
	AddToPath func(dir string) (added bool, err error)
}

// Result describes where slackcli ended up.
type Result struct {
	Path      string
	Dir       string
	Already   bool
	PathAdded bool
	Declined  bool
}

func binaryName() string {
	if runtime.GOOS == "windows" {
		return "slackcli.exe"
	}
	return "slackcli"
}

// Run installs into the first folder where the copy runs.
func Run(ctx context.Context, o Options) (Result, error) {
	if len(o.Dirs) == 0 {
		return Result{}, errors.New("no install folder — run: slackcli setup --install-dir <folder>")
	}
	if o.Log == nil {
		o.Log = io.Discard
	}
	if o.Verify == nil {
		o.Verify = verify
	}
	if o.AddToPath == nil {
		o.AddToPath = AddToUserPath
	}
	if o.Self == "" {
		self, err := os.Executable()
		if err != nil {
			return Result{}, fmt.Errorf("find the running slackcli binary: %w — run: slackcli setup --no-install", err)
		}
		o.Self = self
	}
	selfInfo, err := os.Stat(o.Self)
	if err != nil {
		return Result{}, fmt.Errorf("read the running slackcli binary: %w — run: slackcli setup --no-install", err)
	}

	asked := false
	var failures []error
	for i, dir := range o.Dirs {
		target := filepath.Join(dir, binaryName())
		if info, err := os.Stat(target); err == nil && os.SameFile(selfInfo, info) {
			return finish(Result{Path: target, Dir: dir, Already: true}, o)
		}
		if !asked {
			asked = true
			if o.Confirm != nil && !o.Confirm(dir) {
				return Result{Declined: true, Dir: dir}, nil
			}
		}
		if i > 0 {
			fmt.Fprintf(o.Log, "Trying %s instead.\n", dir)
		}
		if err := copyFile(o.Self, target); err != nil {
			failures = append(failures, err)
			continue
		}
		if err := o.Verify(ctx, target); err != nil {
			_ = os.Remove(target)
			fmt.Fprintf(o.Log, "Windows did not let %s run (%v).\n", target, err)
			failures = append(failures, fmt.Errorf("%w from %s: %v", ErrBlocked, dir, err))
			continue
		}
		return finish(Result{Path: target, Dir: dir}, o)
	}
	return Result{}, errors.Join(failures...)
}

func finish(result Result, o Options) (Result, error) {
	added, err := o.AddToPath(result.Dir)
	if err != nil {
		return result, fmt.Errorf("slackcli is at %s but adding %s to your PATH failed: %w — add it in Settings > System > About > Advanced system settings > Environment Variables, or run slackcli by its full path", result.Path, result.Dir, err)
	}
	result.PathAdded = added
	return result, nil
}

func copyFile(src, target string) error {
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("read %s: %w", src, err)
	}
	defer in.Close()
	tmp, err := os.CreateTemp(dir, ".slackcli-*.tmp")
	if err != nil {
		return fmt.Errorf("write to %s: %w", dir, err)
	}
	_, copyErr := io.Copy(tmp, in)
	closeErr := tmp.Close()
	if err := errors.Join(copyErr, closeErr); err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("copy slackcli to %s: %w", dir, err)
	}
	if err := os.Chmod(tmp.Name(), 0o755); err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("copy slackcli to %s: %w", dir, err)
	}
	if err := os.Rename(tmp.Name(), target); err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("replace %s: %w — close other running slackcli windows and retry: slackcli setup", target, err)
	}
	return nil
}

func verify(ctx context.Context, path string) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "version").Output()
	if err != nil {
		return err
	}
	if !strings.Contains(string(out), "slackcli") {
		return errors.New("unexpected output from slackcli version")
	}
	return nil
}

func appendPath(list, dir string, expand func(string) string) (string, bool) {
	clean := func(entry string) string {
		return strings.ToLower(strings.TrimRight(strings.TrimSpace(entry), `\/`))
	}
	want := clean(dir)
	for _, entry := range strings.Split(list, ";") {
		if clean(entry) == want || clean(expand(entry)) == want {
			return list, false
		}
	}
	list = strings.TrimRight(list, ";")
	if list == "" {
		return dir, true
	}
	return list + ";" + dir, true
}
