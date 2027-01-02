package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/slack"
	"murilinho/internal/store"
)

func TestTunnelCommand(t *testing.T) {
	root := t.TempDir()
	db, err := store.Open(root, true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = initDB(db); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("INSERT INTO config VALUES('offset','0')"); err != nil {
		t.Fatal(err)
	}
	var log strings.Builder
	for i, text := range []string{"Túnel abrir", "tunel status", "tunnel fechar"} {
		e := Event{"kind": "request", "user": event.Owner, "channel": event.BotDM, "ts": slack.Stamp(time.Now().Add(time.Duration(i) * time.Second)), "text": text}
		for k, v := range (Event{"attachments": true, "files": true, "channel": "COTHER", "user": "UOTHER", "bot_id": "BOTHER", "edited": true, "subtype": "file_share", "_review_resume": true}) {
			original := e[k]
			e[k] = v
			if _, ok := tunnelRequest(e); ok {
				t.Fatal(k)
			}
			e[k] = original
		}
		log.WriteString(base.JSON(e) + "\n")
	}
	if err = os.WriteFile(filepath.Join(root, "events.log"), []byte(log.String()), 0600); err != nil {
		t.Fatal(err)
	}
	r := Runtime{Root: root, DB: db}
	if err = r.intake(); err != nil {
		t.Fatal(err)
	}
	var ops []string
	for range 4 {
		if err = r.handleTunnel(context.Background(), func(_ context.Context, _ string, op string) string { ops = append(ops, op); return "ok" }); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Join(ops, ",") != "abrir,status,fechar" {
		t.Fatal(ops)
	}
}
func TestEphemeralOwnerOnly(t *testing.T) {
	prev := event.Team
	event.Team = "TFIXTURE"
	defer func() { event.Team = prev }()
	for _, mode := range []string{"success", "wrongDM", "wrongBot", "rejected"} {
		posts, reads := 0, 0
		ok := ephemeralAccess(context.Background(), slack.Client{}, func(_ context.Context, method string, p map[string]any) (Event, error) {
			switch method {
			case "auth.test":
				if mode == "wrongBot" {
					return Event{}, nil
				}
				return Event{"team_id": event.Team, "user_id": event.BotUser}, nil
			case "conversations.open":
				if mode == "wrongDM" {
					return Event{}, nil
				}
				if p["users"] != event.Owner {
					t.Fatal("wrong owner")
				}
				return Event{"channel": Event{"id": event.BotDM}}, nil
			case "chat.postEphemeral":
				posts++
				if p["channel"] != event.BotDM || p["user"] != event.Owner || (posts == 1 && strings.Contains(p["text"].(string), "fixture-only")) || (posts == 2 && (p["text"] != "fixture-only" || p["mrkdwn"] != false)) {
					t.Fatal("incorrect audience")
				}
				return Event{"ok": mode == "success"}, nil
			default:
				t.Fatal("unexpected persistent send")
				return nil, nil
			}
		}, func(_ string, e Event) (Event, error) {
			reads++
			if e["action"] == "verify" {
				return Event{"verified": e["candidate"] == "fixture-only"}, nil
			}
			return Event{"ready": true, "url": "https://test.trycloudflare.com", "password": "fixture-only"}, nil // ggignore
		})
		if ok != (mode == "success") || (ok && posts != 2) || (mode == "rejected" && posts != 1) || posts > 2 || strings.HasPrefix(mode, "wrong") && reads > 0 {
			t.Fatal(mode)
		}
	}
}

func TestRemoteRoutes(t *testing.T) {
	for route, want := range map[string]bool{"GET /": true, "GET /api/state": true, "POST /api/admin": true, "GET /api/works": true, "GET /api/talk": true, "POST /api/talk/1700000000.000001": true, "GET /api/talk/files/7": true, "POST /api/talk/upload": true, "POST /api/talk/upload/x": false, "GET /api/talk/files/../../token": false, "GET /api/escuta": false, "GET /token": false, "POST /api/works": false, "GET /../token": false} {
		method, path, _ := strings.Cut(route, " ")
		if remoteRoute(method, path) != want {
			t.Error(route)
		}
	}
}
