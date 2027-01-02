package gate

import (
	"database/sql"
	"regexp"

	"murilinho/internal/engine"
	"murilinho/internal/store"
)

// ModeCmd is the command that shows or changes the permission mode.
var ModeCmd = regexp.MustCompile(`^permiss[aã]o(?: (status|perguntar|perigoso|admin|god|god mode))?$`)

func permissionLabel(mode string) string {
	return map[string]string{
		engine.ModeAsk:   "perguntar · pede aprovação para cada ferramenta que o motor submeter",
		engine.ModeRisk:  "perigoso · leituras passam e o restante pede aprovação, até você liberar a conversa",
		engine.ModeAdmin: "admin (god mode) · executa sem perguntar",
	}[mode]
}
func canonicalMode(v string) string {
	switch v {
	case "god", "god mode":
		return engine.ModeAdmin
	case engine.ModeAsk, engine.ModeAdmin:
		return v
	}
	return engine.ModeRisk
}

// Mode is the permission mode in use. Modes apply only to requests of the
// owner.
func Mode(q store.Query) string {
	var v string
	if q.QueryRow("SELECT value FROM config WHERE key='permission_mode'").Scan(&v) != nil {
		return engine.ModeRisk
	}
	return canonicalMode(v)
}

// SetMode runs the command of the mode.
func SetMode(tx *sql.Tx, v string) (string, error) {
	if v != "" && v != "status" {
		if _, err := tx.Exec("INSERT OR REPLACE INTO config VALUES('permission_mode',?)", canonicalMode(v)); err != nil {
			return "", err
		}
	}
	return "Permissão: " + permissionLabel(canonicalMode(store.Conf(tx, "permission_mode", engine.ModeRisk))), nil
}
