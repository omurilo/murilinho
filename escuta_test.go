package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestEscutaPhase(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", "")
	dir, err := escutaFolder()
	if err != nil || !strings.HasPrefix(dir, home) {
		t.Fatal(dir, err)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if panelRead.MatchString("/api/escuta") || escutaPhase(time.Now()) != "unknown" {
		t.Fatal("unexpected access or status")
	}
	path := filepath.Join(dir, "phase")
	for _, phase := range []string{"recording", "paused", "finishing", "idle", "private text", "recording\n", "recording extra content"} {
		if err := os.WriteFile(path, []byte(phase), 0600); err != nil {
			t.Fatal(err)
		}
		want := "unknown"
		if panelIn(phase, "recording", "paused", "finishing", "idle") {
			want = phase
		}
		if got := escutaPhase(time.Now()); got != want {
			t.Fatalf("status %q, want %q", got, want)
		}
		if escutaPhase(time.Now().Add(time.Minute)) != "unknown" {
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
	if escutaPhase(time.Now()) != "unknown" {
		t.Fatal("followed symlink")
	}
}
