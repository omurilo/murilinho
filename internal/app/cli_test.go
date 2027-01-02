package app

import (
	"strings"
	"testing"

	"murilinho/internal/gate"
)

func TestEnglishTerminalCommands(t *testing.T) {
	for in, want := range map[string]string{
		"update":                "atualização status",
		"update status":         "atualização status",
		"update auto":           "atualização auto",
		"update manual":         "atualização manual",
		"update channel beta":   "atualização canal beta",
		"update channel stable": "atualização canal estável",
		"upgrade":               "atualizar",
		"rollback":              "rollback",
		"engine claude":         "motor claude",
		"permission ask":        "permissao perguntar",
		"permission dangerous":  "permissao perigoso",
		"permission admin":      "permissao admin",
		"permissao perigoso":    "permissao perigoso",
		"remote access":         "remote access",
		"stop":                  "stop",
	} {
		if got := strings.Join(nativeArgs(strings.Fields(in)), " "); got != want {
			t.Errorf("%q virou %q, esperado %q", in, got, want)
		}
	}
	for _, in := range []string{"update", "update auto", "update channel beta", "update channel stable", "upgrade", "rollback"} {
		if key, _ := matchCommand(strings.Join(nativeArgs(strings.Fields(in)), " ")); key != "updates" {
			t.Errorf("%q não chega ao comando de atualização", in)
		}
	}
	for _, in := range []string{"permission ask", "permission dangerous", "permission admin", "permission status"} {
		if !gate.ModeCmd.MatchString(strings.Join(nativeArgs(strings.Fields(in)), " ")) {
			t.Errorf("%q não chega ao modo de permissão", in)
		}
	}
}
