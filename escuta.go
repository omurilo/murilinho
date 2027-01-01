package main

import (
	"io"
	"os"
	"path/filepath"
	"time"
)

// Only the local panel can read this short-lived signal. Never return file contents.
func escutaPhase(now time.Time) string {
	home, err := os.UserHomeDir()
	if err != nil {
		return "unknown"
	}
	path := filepath.Join(home, "Library", "Application Support", "Murilinho Escuta", "phase")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 16 {
		return "unknown"
	}
	f, err := os.Open(path)
	if err != nil {
		return "unknown"
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil || !os.SameFile(info, stat) || now.Sub(stat.ModTime()) > 15*time.Second || stat.ModTime().After(now.Add(time.Second)) {
		return "unknown"
	}
	b, err := io.ReadAll(io.LimitReader(f, 17))
	if err == nil {
		switch string(b) {
		case "idle", "starting", "recording", "pausing", "paused", "finishing":
			return string(b)
		}
	}
	return "unknown"
}
