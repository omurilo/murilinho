package app

import (
	"testing"

	"murilinho/internal/event"
)

func TestPermissionCommand(t *testing.T) {
	db, _, _ := panelFixture(t)
	send := func(e Event) string {
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		out, err := command(tx, 1, e)
		if err != nil || tx.Commit() != nil {
			t.Fatal(err)
		}
		return out
	}
	ask := func(text string) Event {
		return Event{"kind": "request", "user": event.Owner, "channel": event.BotDM, "text": text}
	}
	if permissionMode(db) != modeRisk {
		t.Fatal("default")
	}
	for text, want := range map[string]string{"permissão god mode": modeAdmin, "permissao perguntar": modeAsk, "permissão perigoso": modeRisk} {
		if send(ask(text)); permissionMode(db) != want {
			t.Fatal(text)
		}
	}
	send(ask("permissão perigoso"))
	bad := ask("permissão admin")
	bad["channel"] = "COUTRO"
	send(bad)
	bad = ask("permissão admin")
	bad["user"] = "UOUTRO"
	send(bad)
	if permissionMode(db) != modeRisk {
		t.Fatal("changed outside the owner's DM")
	}
}
