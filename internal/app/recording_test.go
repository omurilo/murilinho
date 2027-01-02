package app

import "testing"

// Recordings stay out of the panel.
func TestRecordingPanel(t *testing.T) {
	if panelRead.MatchString("/api/escuta") {
		t.Error("the panel serves the sessions")
	}
}
