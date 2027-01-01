package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"murilinho/internal/base"
	"murilinho/internal/slack"
	"murilinho/internal/store"
)

func TestCloudflareZones(t *testing.T) {
	for host, ok := range map[string]bool{"demo.trycloudflare.com": true, "demo.z1.trycloudflare.com": true, "demo.z12.trycloudflare.com": true, "demo.z1.trycloudflare.com.example.org": false, "demo.example.com": false} {
		m := tunnelHost.FindStringSubmatch("| https://" + host + " |")
		if (m != nil) != ok || ok && m[1] != host {
			t.Fatal(host)
		}
	}
}
func TestVerifyRemoteLogin(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/login" {
			_, _ = w.Write([]byte(`<form action="/_login"><input name="password"></form>`))
			return
		}
		if r.URL.Path == "/invalid" {
			_, _ = w.Write([]byte("unknown site"))
			return
		}
		http.Error(w, "unavailable", 502)
	}))
	defer server.Close()
	for _, path := range []string{"/login", "/invalid", "/error"} {
		if checkLogin(context.Background(), server.Client(), server.URL+path) != (path == "/login") {
			t.Fatal(path)
		}
	}
}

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
		e := Event{"kind": "request", "user": owner, "channel": botDM, "ts": slack.Stamp(time.Now().Add(time.Duration(i) * time.Second)), "text": text}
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
	prev := slackTeam
	slackTeam = "TFIXTURE"
	defer func() { slackTeam = prev }()
	for _, mode := range []string{"success", "wrongDM", "wrongBot", "rejected"} {
		posts, reads := 0, 0
		ok := ephemeralAccess(context.Background(), slack.Client{}, func(_ context.Context, method string, p map[string]any) (Event, error) {
			switch method {
			case "auth.test":
				if mode == "wrongBot" {
					return Event{}, nil
				}
				return Event{"team_id": slackTeam, "user_id": botUser}, nil
			case "conversations.open":
				if mode == "wrongDM" {
					return Event{}, nil
				}
				if p["users"] != owner {
					t.Fatal("wrong owner")
				}
				return Event{"channel": Event{"id": botDM}}, nil
			case "chat.postEphemeral":
				posts++
				if p["channel"] != botDM || p["user"] != owner || (posts == 1 && strings.Contains(p["text"].(string), "fixture-only")) || (posts == 2 && (p["text"] != "fixture-only" || p["mrkdwn"] != false)) {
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
