package app

import (
	"testing"

	"murilinho/internal/engine"
)

// The engine must not turn on a microphone without the owner knowing.
func TestRecordingAsks(t *testing.T) {
	for command, held := range map[string]bool{
		"~/.murilinho/murilinho escuta record --app Slack": true, "script -qc './murilinho escuta gravar' x": true, "parec --raw > /tmp/a": true, "./murilinho escuta open": true,
		"pw-record /tmp/a.wav": true, "ffmpeg -f pulse -i default /tmp/a.wav": true, "ffmpeg -i video.mp4 som.wav": false, "go test -run Escuta": false, "git log --grep escuta": false,
	} {
		if got := gateRecord.MatchString(command); got != held {
			t.Error(command, got)
		}
		if held && (!gateAlwaysAsks(command) || len(talkHeld("/perfil", engine.ClaudeTool, Event{"tool_name": "Bash", "input": Event{"command": command}})) == 0) {
			t.Error("does not ask", command)
		}
	}
	if !secretPath.MatchString("/home/ana/.local/share/murilinho-escuta/chaves/archive-v1.key") {
		t.Error("the key file is not protected")
	}
	if panelRead.MatchString("/api/escuta") {
		t.Error("the panel serves the sessions")
	}
}
