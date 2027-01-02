package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"murilinho/internal/engine"
	"murilinho/internal/event"
	"murilinho/internal/slack"
	"murilinho/internal/store"
)

type fixtureAccount struct{ user, team string }

func TestAppIdentityFromOwnPost(t *testing.T) {
	recent := Event{"messages": []any{Event{"user": "UOTHER", "bot_id": "BB", "app_id": "AOTHER"}, Event{"user": "UB", "bot_id": "BOTHER", "app_id": "AOTHER"}, Event{"user": "UB", "bot_id": "BB", "bot_profile": Event{"app_id": "AOK"}}}}
	if ownPostApp(recent, "UB", "BB") != "AOK" || ownPostApp(recent, "UB", "B3") != "" {
		t.Fatal("unverified app")
	}
}

func (f fixtureAccount) Call(_ context.Context, method string, _ map[string]any) (Event, error) {
	if method == "auth.test" {
		return Event{"user_id": "UBOT", "bot_id": "BAPP", "team_id": "TTEAM", "app_id": "AAPP", "user": "Demo"}, nil
	}
	return Event{"channel": Event{"id": "DBOTDM"}}, nil
}
func (f fixtureAccount) UserRead(context.Context, string, map[string]any) (Event, error) {
	return Event{"team_id": f.team, "user_id": f.user}, nil
}
func (f fixtureAccount) DiscoverSelf(context.Context, string) (string, error) { return "", nil }

func TestIndependentProfileLifecycle(t *testing.T) {
	old := event.Identity{Owner: event.Owner, Bot: event.BotUser, DM: event.BotDM, Self: event.SelfDM, Team: event.Team, App: event.AppID, Name: event.BotName}
	pattern := event.Mention
	t.Cleanup(func() {
		event.Owner, event.BotUser, event.BotDM, event.SelfDM, event.Team, event.AppID, event.BotName = old.Owner, old.Bot, old.DM, old.Self, old.Team, old.App, old.Name
		event.Mention = pattern
	})
	root := t.TempDir()
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	setupDemo := func(user, team string) error { return setupWith(ctx, root, fixtureAccount{user, team}) }
	if setupDemo("UOWNER", "TOTHER") == nil {
		t.Fatal("cross workspace")
	}
	must(setupDemo("UOWNER", "TTEAM"))
	path := filepath.Join(root, "PERSONA.md")
	b, err := os.ReadFile(path)
	must(err)
	if string(b) != defaultPersona {
		t.Fatal("persona")
	}
	must(os.WriteFile(path, []byte("Estilo exclusivo"), 0600))
	must(setupDemo("UOWNER", "TTEAM"))
	if setupDemo("UOTHER", "TTEAM") == nil {
		t.Fatal("rebound identity")
	}
	db, err := store.Open(root, false)
	must(err)
	defer db.Close()
	r := Runtime{Root: root, DB: db, History: func(context.Context, Event, string) ([]Event, error) { return nil, nil }}
	log := filepath.Join(root, "events.log")
	must(os.WriteFile(log, []byte(first+"\n"), 0600))
	must(r.intake())
	d := Dispatcher{DB: db, Clock: func() time.Time { return time.Now().Add(10 * time.Second) }}
	j, err := d.reserve()
	must(err)
	if j == nil {
		t.Fatal("pending")
	}
	r.Execute = func(ctx context.Context, q engine.Request) (string, string, map[string]int, error) {
		if !strings.Contains(q.Prompt, "Estilo exclusivo") {
			t.Fatal("lost persona")
		}
		if q.Investigation {
			if q.Session != "" || !q.ReadOnly || q.Approve != nil || q.Controls != nil {
				t.Fatal("session leak")
			}
			return "temporary", "resultado", nil, nil
		}
		extra := strings.Replace(strings.Replace(second, "complemento", "em paralelo, analisa o contexto", 1), `"2"`, `"3"`, 1)
		f, err := os.OpenFile(log, os.O_APPEND|os.O_WRONLY, 0600)
		must(err)
		_, err = f.WriteString(second + "\n" + extra + "\n")
		must(err)
		must(f.Close())
		must(r.intake())
		bg, err := d.reserve()
		must(err)
		if bg == nil || !bg.Background {
			t.Fatal("background blocked")
		}
		_, err = r.perform(ctx, *bg)
		must(err)
		c := q.Controls()
		if len(c) != 1 {
			t.Fatal("missing steering", len(c))
		}
		for _, state := range []string{"sent", "accepted"} {
			must(q.Ack(c[0].Str("id"), state))
		}
		return "persistent", "feito", nil, nil
	}
	_, err = r.perform(ctx, *j)
	must(err)
	for range 2 {
		ok, err := deliverOne(ctx, db, func(_ context.Context, p slack.Post) (slack.Receipt, error) {
			if p.Channel != event.BotDM || p.Thread != "1" {
				t.Fatal("destination")
			}
			return slack.Receipt{OK: true, TS: "4"}, nil
		}, time.Now)
		must(err)
		if !ok {
			t.Fatal("outbox")
		}
	}
	must(r.intake())
	must(db.Close())
	reopened, err := store.Open(root, false)
	must(err)
	defer reopened.Close()
	must(initDB(reopened))
	must(recoverJobs(reopened))
	var n int
	must(reopened.QueryRow("SELECT count(*) FROM jobs WHERE status='done'").Scan(&n))
	if n != 3 {
		t.Fatal(n)
	}
	must(reopened.QueryRow("SELECT count(*) FROM sessions WHERE session_id='persistent' AND last_ts='2'").Scan(&n))
	if n != 1 {
		t.Fatal("checkpoint")
	}
	must(reopened.QueryRow("SELECT json_array_length(input_events) FROM jobs WHERE id=1").Scan(&n))
	if n != 2 {
		t.Fatal("lost control")
	}
}
