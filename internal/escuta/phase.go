// Package escuta transcribes calls on the owner's computer. On the Mac it only
// installs the app of escuta/mac. On Linux it records, keeps the encrypted
// sessions and serves the window of escuta/linux.
package escuta

import (
	"io"
	"os"
	"path/filepath"
	"time"
)

// Only the local panel can read this short-lived signal. Never return file contents.
func Phase(now time.Time) string {
	folder, err := dataFolder()
	if err != nil {
		return "unknown"
	}
	path := filepath.Join(folder, "phase")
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

// object is a JSON object of the window.
type object map[string]any

func (o object) str(k string) string { v, _ := o[k].(string); return v }
