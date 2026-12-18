package install

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakePath struct{ dirs []string }

func (f *fakePath) add(dir string) (bool, error) {
	f.dirs = append(f.dirs, dir)
	return true, nil
}

func selfBinary(t *testing.T) string {
	t.Helper()
	self := filepath.Join(t.TempDir(), binaryName())
	if err := os.WriteFile(self, []byte("binary v2"), 0o755); err != nil {
		t.Fatal(err)
	}
	return self
}

func TestRunFallsBackWhenBlocked(t *testing.T) {
	blocked, allowed := filepath.Join(t.TempDir(), "blocked"), filepath.Join(t.TempDir(), "allowed")
	path := &fakePath{}
	confirms := 0
	result, err := Run(context.Background(), Options{
		Dirs:    []string{blocked, allowed},
		Confirm: func(string) bool { confirms++; return true },
		Self:    selfBinary(t),
		Verify: func(_ context.Context, p string) error {
			if strings.HasPrefix(p, blocked) {
				return errors.New("Access is denied")
			}
			return nil
		},
		AddToPath: path.add,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Dir != allowed || !result.PathAdded || result.Already || confirms != 1 {
		t.Fatalf("result = %+v, confirms = %d", result, confirms)
	}
	if got, _ := os.ReadFile(result.Path); string(got) != "binary v2" {
		t.Fatalf("installed content = %q", got)
	}
	if _, err := os.Stat(filepath.Join(blocked, binaryName())); !os.IsNotExist(err) {
		t.Fatal("the blocked copy must be removed")
	}
	if len(path.dirs) != 1 || path.dirs[0] != allowed {
		t.Fatalf("PATH additions = %v", path.dirs)
	}
	leftovers, _ := filepath.Glob(filepath.Join(allowed, ".slackcli-*"))
	if len(leftovers) != 0 {
		t.Fatalf("temporary files left behind: %v", leftovers)
	}
}

func TestRunReplacesOlderVersion(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, binaryName()), []byte("binary v1"), 0o755); err != nil {
		t.Fatal(err)
	}
	result, err := Run(context.Background(), Options{
		Dirs: []string{dir}, Confirm: func(string) bool { return true }, Self: selfBinary(t),
		Verify: func(context.Context, string) error { return nil }, AddToPath: (&fakePath{}).add,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(result.Path); string(got) != "binary v2" {
		t.Fatalf("installed content = %q", got)
	}
}

func TestRunAlreadyInstalled(t *testing.T) {
	self := selfBinary(t)
	path := &fakePath{}
	result, err := Run(context.Background(), Options{
		Dirs: []string{filepath.Dir(self)}, Self: self, AddToPath: path.add,
		Confirm: func(string) bool { t.Fatal("no prompt when already installed"); return false },
		Verify:  func(context.Context, string) error { return errors.New("must not run") },
	})
	if err != nil || !result.Already || result.Path != filepath.Join(filepath.Dir(self), binaryName()) || len(path.dirs) != 1 {
		t.Fatalf("re-run = %+v, %v, PATH additions %v", result, err, path.dirs)
	}
}

func TestRunDeclined(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "target")
	result, err := Run(context.Background(), Options{
		Dirs: []string{dir}, Confirm: func(string) bool { return false }, Self: selfBinary(t),
		AddToPath: func(string) (bool, error) { t.Fatal("PATH must not change"); return false, nil },
	})
	if err != nil || !result.Declined {
		t.Fatalf("declined = %+v, %v", result, err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("nothing may be created when declined")
	}
}

func TestRunAllBlocked(t *testing.T) {
	_, err := Run(context.Background(), Options{
		Dirs: []string{t.TempDir(), t.TempDir()}, Confirm: func(string) bool { return true }, Self: selfBinary(t),
		Verify:    func(context.Context, string) error { return errors.New("Access is denied") },
		AddToPath: func(string) (bool, error) { t.Fatal("PATH must not change"); return false, nil },
	})
	if !errors.Is(err, ErrBlocked) {
		t.Fatalf("err = %v, want ErrBlocked", err)
	}
}

func TestAppendPath(t *testing.T) {
	expand := func(s string) string { return strings.ReplaceAll(s, "%LOCALAPPDATA%", `C:\Users\d\AppData\Local`) }
	dir := `C:\Users\d\AppData\Local\Programs\slackcli`
	tests := []struct {
		list, want string
		added      bool
	}{
		{"", dir, true},
		{`C:\Windows;`, `C:\Windows;` + dir, true},
		{`C:\Windows;c:\users\D\appdata\local\programs\SLACKCLI\`, `C:\Windows;c:\users\D\appdata\local\programs\SLACKCLI\`, false},
		{`%LOCALAPPDATA%\Programs\slackcli;C:\Windows`, `%LOCALAPPDATA%\Programs\slackcli;C:\Windows`, false},
	}
	for _, tt := range tests {
		got, added := appendPath(tt.list, dir, expand)
		if got != tt.want || added != tt.added {
			t.Errorf("appendPath(%q) = %q, %v; want %q, %v", tt.list, got, added, tt.want, tt.added)
		}
	}
}
