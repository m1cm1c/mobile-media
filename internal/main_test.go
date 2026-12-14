package internal

import (
	"path/filepath"
	"testing"
)

func TestResolveConfiguredPath(t *testing.T) {
	home := t.TempDir()
	t.Run("relative", func(t *testing.T) {
		t.Setenv("HOME", home)
		want := filepath.Join(home, "Pictures")
		if got, err := resolveConfiguredPath("Pictures"); err != nil || got != want {
			t.Fatalf("resolveConfiguredPath returned %q, %v, want %q", got, err, want)
		}
	})
	t.Run("absolute without home", func(t *testing.T) {
		t.Setenv("HOME", "")
		want := filepath.Join(home, "photos")
		if got, err := resolveConfiguredPath(want); err != nil || got != want {
			t.Fatalf("resolveConfiguredPath returned %q, %v, want %q", got, err, want)
		}
	})
}
