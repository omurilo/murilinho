package app

import (
	"database/sql"
	"regexp"

	"murilinho/internal/engine"
	"murilinho/internal/store"
)

// Permission modes apply only to requests authenticated as the owner. Guest,
// background and read-only runs never reach them.
const (
	modeAsk   = engine.ModeAsk
	modeRisk  = engine.ModeRisk
	modeAdmin = engine.ModeAdmin
)

var permissionCmd = regexp.MustCompile(`^permiss[aã]o(?: (status|perguntar|perigoso|admin|god|god mode))?$`)

func permissionLabel(mode string) string {
	return map[string]string{
		modeAsk:   "perguntar · pede aprovação para cada ferramenta que o motor submeter",
		modeRisk:  "perigoso · leituras passam e o restante pede aprovação, até você liberar a conversa",
		modeAdmin: "admin (god mode) · executa sem perguntar",
	}[mode]
}
func canonicalMode(v string) string {
	switch v {
	case "god", "god mode":
		return modeAdmin
	case modeAsk, modeAdmin:
		return v
	}
	return modeRisk
}
func permissionMode(db *sql.DB) string {
	var v string
	if db.QueryRow("SELECT value FROM config WHERE key='permission_mode'").Scan(&v) != nil {
		return modeRisk
	}
	return canonicalMode(v)
}
func setPermission(tx *sql.Tx, v string) (string, error) {
	if v != "" && v != "status" {
		if _, err := tx.Exec("INSERT OR REPLACE INTO config VALUES('permission_mode',?)", canonicalMode(v)); err != nil {
			return "", err
		}
	}
	return "Permissão: " + permissionLabel(canonicalMode(store.Conf(tx, "permission_mode", modeRisk))), nil
}
