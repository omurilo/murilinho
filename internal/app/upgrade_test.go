package app

import (
	"database/sql"
	"testing"

	"murilinho/internal/store"
)

// Only the owner changes the version, and only with a command of its own.
func TestUpdateCommandOwner(t *testing.T) {
	db, root, _ := panelFixture(t)
	if err := store.Tx(db, func(tx *sql.Tx) error {
		for _, e := range []Event{
			{"kind": "request", "user": owner, "channel": "COTHER", "text": "atualizar"},
			{"kind": "request", "user": owner, "channel": botDM, "text": "rollback", "edited": true},
			{"kind": "request", "user": "other", "channel": botDM, "text": "atualização auto"},
		} {
			if _, err := command(tx, 1, e); err != nil {
				return err
			}
		}
		if store.Conf(tx, "update_mode", "") != "" || store.Conf(tx, "update_request", "") != "" {
			t.Fatal("unauthorized update")
		}
		if _, err := updateCommand(tx, root, "motor codex"); err == nil {
			t.Fatal("invalid panel command")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
