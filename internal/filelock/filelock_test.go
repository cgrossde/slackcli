package filelock

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestAcquireSerializesCallers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.lock")
	release, err := Acquire(context.Background(), path)
	if err != nil {
		t.Fatalf("first Acquire: %v", err)
	}
	defer release()

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if _, err := Acquire(ctx, path); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second Acquire error = %v, want deadline exceeded", err)
	}

	if err := release(); err != nil {
		t.Fatalf("release: %v", err)
	}
	secondRelease, err := Acquire(context.Background(), path)
	if err != nil {
		t.Fatalf("Acquire after release: %v", err)
	}
	if err := secondRelease(); err != nil {
		t.Fatalf("second release: %v", err)
	}
}
