package rules

import (
	"testing"

	"murilinho/internal/engine"
)

// Whoever knows the password of the panel speaks as the owner, so the engine
// never touches it on its own, in any writing.
func TestPanelPasswordAsks(t *testing.T) {
	for _, cmd := range []string{"./murilinho panel password", "~/.murilinho/murilinho painel senha", "script -q /dev/null '/perfil/murilinho' panel password"} {
		if readOnlyShell("/perfil", "/perfil", cmd) || !AlwaysAsks(cmd) || len(Held("/perfil", engine.ClaudeTool, Event{"tool_name": "Bash", "cwd": "/perfil", "input": Event{"command": cmd}})) == 0 {
			t.Error("does not ask", cmd)
		}
	}
	if AlwaysAsks("ls internal/panel") {
		t.Error("ordinary folder")
	}
}
