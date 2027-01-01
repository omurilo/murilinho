package escuta

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestPhase(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", "")
	dir, err := dataFolder()
	if err != nil || !strings.HasPrefix(dir, home) {
		t.Fatal(dir, err)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if Phase(time.Now()) != "unknown" {
		t.Fatal("unexpected access or status")
	}
	path := filepath.Join(dir, "phase")
	for _, phase := range []string{"recording", "paused", "finishing", "idle", "private text", "recording\n", "recording extra content"} {
		if err := os.WriteFile(path, []byte(phase), 0600); err != nil {
			t.Fatal(err)
		}
		want := "unknown"
		if slices.Contains([]string{"recording", "paused", "finishing", "idle"}, phase) {
			want = phase
		}
		if got := Phase(time.Now()); got != want {
			t.Fatalf("status %q, want %q", got, want)
		}
		if Phase(time.Now().Add(time.Minute)) != "unknown" {
			t.Fatal("stale capture")
		}
	}
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".old", []byte("recording"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path+".old", path); err != nil {
		t.Fatal(err)
	}
	if Phase(time.Now()) != "unknown" {
		t.Fatal("followed symlink")
	}
}
