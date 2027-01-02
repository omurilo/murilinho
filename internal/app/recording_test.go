package app

import (
	"testing"

	"murilinho/internal/panel"
)

// Recordings stay out of the panel.
func TestRecordingPanel(t *testing.T) {
	if panel.Reads.MatchString("/api/escuta") {
		t.Error("the panel serves the sessions")
	}
}
