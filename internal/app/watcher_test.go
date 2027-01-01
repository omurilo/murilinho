package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"murilinho/internal/base"
	"murilinho/internal/slack"
)

func TestWatcherIdentity(t *testing.T) {
	oldTeam, oldApp := slackTeam, botAppID
	t.Cleanup(func() { slackTeam, botAppID = oldTeam, oldApp })
	slackTeam, botAppID = "TLOCAL", "ALOCAL"
	payload := Event{"api_app_id": botAppID, "team_id": slackTeam}
	m := Event{"type": "message", "channel_type": "im", "channel": botDM, "ts": "22.1", "user": owner, "text": "autorizar #1 #2"}
	payload["event"] = m
	if e := watchSocketEvent(payload); e.Str("kind") != "request" || e.Str("user") != owner {
		t.Fatal(e)
	}
	for _, k := range []string{"api_app_id", "team_id"} {
		old := payload[k]
		payload[k] = "OTHER"
		if e := watchSocketEvent(payload); e != nil {
			t.Fatal("evento de outra instalação")
		}
		delete(payload, k)
		if e := watchSocketEvent(payload); e != nil {
			t.Fatal("evento sem origem")
		}
		payload[k] = old
	}
	for k, v := range (Event{"subtype": "message_changed", "bot_id": "BOTHER", "bot": true, "edited": Event{"ts": "23.1"}, "user": "UOTHER"}) {
		old := m[k]
		m[k] = v
		if e := watchSocketEvent(payload); e != nil {
			t.Fatalf("identidade indevida %s", k)
		}
		m[k] = old
	}
	m["channel"] = "DOTHER"
	m["type"] = "app_mention"
	m["text"] = "<@" + botUser + "> olha isso"
	if e := watchSocketEvent(payload); e.Str("kind") != "request" || e.Str("thread_ts") != "22.1" {
		t.Fatal(e)
	}
	m["user"] = "UOTHER"
	if e := watchSocketEvent(payload); e != nil {
		t.Fatal("DM pessoal de terceiro foi roteada")
	}
}
func TestWatcherCursorAndDedup(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "events.log"), []byte("incompleto"), 0600); err != nil {
		t.Fatal(err)
	}
	failed := true
	api := func(ctx context.Context, who, method string, p map[string]any) (Event, error) {
		if p["cursor"] == "mais" {
			if failed {
				return nil, errors.New("network")
			}
			return Event{"messages": []Event{{"ts": "11.2", "text": "primeiro", "user": owner}}}, nil
		}
		return Event{"messages": []Event{{"ts": "13.7", "text": "segundo", "user": owner}}, "response_metadata": Event{"next_cursor": "mais"}}, nil
	}
	w, err := newSlackWatcher(root, api, time.Unix(10, 0))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err = w.direct(ctx, "bot_token", botDM, &w.botLast); err != nil || w.botLast != "10.000000" {
		t.Fatal(w.botLast, err)
	}
	failed = false
	if err = w.direct(ctx, "bot_token", botDM, &w.botLast); err != nil {
		t.Fatal(err)
	}
	if err = w.emit(Event{"kind": "request", "channel": botDM, "ts": "13.7", "via_socket": true}); err != nil {
		t.Fatal(err)
	}
	if err = w.save(); err != nil {
		t.Fatal(err)
	}
	next, err := newSlackWatcher(root, api, time.Unix(50, 0))
	if err != nil || next.botLast != "13.7" {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, "events.log"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 3 || lines[0] != "incompleto" || !strings.Contains(lines[1], "primeiro") || !strings.Contains(lines[2], "segundo") {
		t.Fatal(lines)
	}
}
func TestWatcherMirrorUncertain(t *testing.T) {
	root := t.TempDir()
	sends := 0
	api := func(ctx context.Context, who, method string, p map[string]any) (Event, error) {
		if who != "bot_token" || method != "chat.postMessage" || p["channel"] != botDM || !strings.HasPrefix(p["text"].(string), "<@"+owner+"> ") {
			t.Fatal(p)
		}
		sends++
		return nil, errors.New("uncertain")
	}
	w, err := newSlackWatcher(root, api, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	base.Map(w.mirror["threads"])["UOTHER"] = "12.0"
	base.Map(w.mirror["names"])["UOTHER"] = "Outra pessoa"
	for n := 0; n < 2; n++ {
		if err = w.mirrorOne(context.Background(), "DOTHER", Event{"user": "UOTHER"}, Event{"ts": "13.1", "user": "UOTHER", "text": "oi"}, ""); err != nil {
			t.Fatal(err)
		}
		w, err = newSlackWatcher(root, api, time.Now())
		if err != nil {
			t.Fatal(err)
		}
	}
	if sends != 1 {
		t.Fatalf("%d tentativas", sends)
	}
}
func TestWatcherOptionalScopeAndMissingSelf(t *testing.T) {
	previous := selfDM
	t.Cleanup(func() { selfDM = previous })
	selfDM = ""
	var searched, discovered bool
	api := func(ctx context.Context, who, method string, p map[string]any) (Event, error) {
		if method == "conversations.history" && p["channel"] != botDM {
			t.Fatal("consulta inesperada", p)
		}
		if who == "token" {
			if method == "search.messages" {
				searched = true
			}
			return nil, &slack.Problem{Code: "missing_scope"}
		}
		switch method {
		case "conversations.history":
			return Event{"messages": []Event{{"ts": "12.0", "user": owner, "text": "teste"}}}, nil
		case "users.conversations":
			discovered = true
		}
		return Event{}, nil
	}
	w, err := newSlackWatcher(t.TempDir(), api, time.Unix(10, 0))
	if err != nil {
		t.Fatal(err)
	}
	if err = w.poll(context.Background(), 0); err != nil || w.botLast != "12.0" || !searched || !discovered {
		t.Fatal(err, w.botLast, searched, discovered)
	}
}
func TestWatcherBrokenStateFailsClosed(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "all_state.json")
	if err := os.WriteFile(p, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := newSlackWatcher(root, nil, time.Now()); err == nil {
		t.Fatal("estado inválido foi sobrescrito")
	}
	data, err := os.ReadFile(p)
	if err != nil || string(data) != "{" {
		t.Fatal(string(data), err)
	}
}
