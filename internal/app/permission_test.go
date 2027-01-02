package app

import (
	"testing"

	"murilinho/internal/engine"
	"murilinho/internal/event"
	"murilinho/internal/gate"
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
	if gate.Mode(db) != engine.ModeRisk {
		t.Fatal("default")
	}
	for text, want := range map[string]string{"permissão god mode": engine.ModeAdmin, "permissao perguntar": engine.ModeAsk, "permissão perigoso": engine.ModeRisk} {
		if send(ask(text)); gate.Mode(db) != want {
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
	if gate.Mode(db) != engine.ModeRisk {
		t.Fatal("changed outside the owner's DM")
	}
}
