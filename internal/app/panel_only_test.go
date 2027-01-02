package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"murilinho/internal/base"
	"murilinho/internal/engine"
	"murilinho/internal/event"
	"murilinho/internal/message"
	"murilinho/internal/slack"
)

type noNetwork struct{ t *testing.T }

func (n noNetwork) RoundTrip(r *http.Request) (*http.Response, error) {
	n.t.Error("call to the network", r.URL.Path)
	return nil, errors.New("offline")
}

// panelOnly is a profile created without Slack, where any call to it fails.
func panelOnly(t *testing.T) (*roomCase, string) {
	t.Helper()
	c := roomFixture(t)
	old := event.Identity{Owner: event.Owner, Bot: event.BotUser, DM: event.BotDM, Self: event.SelfDM, Team: event.Team, App: event.AppID, Name: event.BotName}
	pattern, client := event.Mention, slack.HTTP
	t.Cleanup(func() {
		event.Owner, event.BotUser, event.BotDM, event.SelfDM, event.Team, event.AppID, event.BotName = old.Owner, old.Bot, old.DM, old.Self, old.Team, old.App, old.Name
		event.Mention, slack.HTTP = pattern, client
	})
	slack.HTTP = &http.Client{Transport: noNetwork{t}}
	for _, name := range []string{"identity.json", "bot_token", "token", "app_token"} {
		os.Remove(filepath.Join(c.r.Root, name))
	}
	if _, err := c.r.DB.Exec("DELETE FROM config WHERE key='go_identity'"); err != nil {
		t.Fatal(err)
	}
	if err := setupPanel(c.r.Root); err != nil {
		t.Fatal(err)
	}
	return c, c.r.Root
}

// A profile without Slack starts, talks and continues in the panel alone.
func TestPanelOnlyProfile(t *testing.T) {
	c, root := panelOnly(t)
	if err := validateIdentity(context.Background(), root, c.r.DB); err != nil {
		t.Fatal(err)
	}
	if !event.PanelOnly() || !event.OwnerHome(event.BotDM) {
		t.Fatal("identity", event.BotDM)
	}
	c.login()
	thread := c.say("", "olha o erro do relatório")
	c.run(func(q engine.Request) string {
		if strings.Contains(q.Prompt, "MENSAGENS NO SLACK") || !strings.Contains(q.Prompt, "SEM SLACK") {
			t.Error("the engine was told about Slack")
		}
		return "achei a causa"
	})
	c.deliver()
	messages := c.messages(thread)
	last := messages[len(messages)-1]
	if !strings.Contains(base.JSON(last), "achei a causa") {
		t.Fatal(last)
	}
	// What only the DM of the bot had now exists here.
	action, value := "", ""
	for _, b := range base.Items(last["blocks"]) {
		for _, x := range base.Items(b["elements"]) {
			if _, ok := agentFollowups[x.Str("action_id")]; ok && action == "" {
				action, value = x.Str("action_id"), x.Str("value")
			}
		}
	}
	if action == "" {
		t.Fatal("no follow-up button", base.JSON(last["blocks"]))
	}
	if code, out := c.ask("POST", "/api/talk", Event{"action": "click", "ts": last["ts"], "button": action, "value": value}); code != 200 {
		t.Fatal(code, out)
	}
	var n int
	if err := c.r.DB.QueryRow("SELECT count(*) FROM jobs WHERE kind='request' AND conversation=?", event.Room+":"+thread).Scan(&n); err != nil || n != 2 {
		t.Fatal("follow-up", n, err)
	}
	for _, tool := range message.Tools(false) {
		if base.In(tool.Str("name"), message.Find, message.Send, message.Edit, message.Delete) {
			t.Error("tool of Slack offered", tool.Str("name"))
		}
	}
	if _, err := (message.Messenger{DB: c.r.DB}).Handle(context.Background(), 1, Event{"tool": message.Send, "input": Event{"destino": "UANA0001", "texto": "oi"}}); err == nil {
		t.Error("message accepted without Slack")
	}
	if ch, _ := watchTarget(Event{}, "thread", "https://demo.slack.com/archives/C0DEMO/p1700000000000100"); ch != "" {
		t.Error("watch of Slack accepted")
	}
}

// Connecting Slack later keeps the conversations with the same person.
func TestPanelOnlyConnectsLater(t *testing.T) {
	c, root := panelOnly(t)
	c.login()
	thread := c.say("", "guarda isso")
	connect := func() error { return setupWith(context.Background(), root, fixtureAccount{"UREAL01", "TTEAM"}) }
	for range 2 { // a setup that stopped in the middle may run again
		if err := connect(); err != nil {
			t.Fatal(err)
		}
	}
	if event.PanelOnly() || event.Owner != "UREAL01" {
		t.Fatal("identity", event.Owner)
	}
	var key, user, author string
	if err := c.r.DB.QueryRow("SELECT (SELECT value FROM config WHERE key='go_identity'),(SELECT json_extract(event,'$.user') FROM jobs WHERE kind='request'),(SELECT author FROM room_messages WHERE ts=?)", thread).Scan(&key, &user, &author); err != nil {
		t.Fatal(err)
	}
	if key != "TTEAM:UREAL01:UBOT:DBOTDM" || user != "UREAL01" || author != "UREAL01" {
		t.Fatal(key, user, author)
	}
	c.say(thread, "continua")
	c.run(func(q engine.Request) string {
		if !strings.Contains(q.Prompt, "guarda isso") {
			t.Error("lost history")
		}
		return "ok"
	})
	if setupPanel(root) == nil {
		t.Error("a Slack profile became a panel one")
	}
	if setupWith(context.Background(), root, fixtureAccount{"UOTHER", "TTEAM"}) == nil {
		t.Error("another person took the profile")
	}
	var id event.Identity
	data, _ := os.ReadFile(filepath.Join(root, "identity.json"))
	if json.Unmarshal(data, &id) != nil || id.Owner != "UREAL01" {
		t.Error("saved identity", id)
	}
}

// Nothing in the menu asks for what this profile does not have.
func TestPanelOnlyMenu(t *testing.T) {
	c, _ := panelOnly(t)
	text, blocks := commandMenu(7)
	for _, s := range []string{text, base.JSON(blocks)} {
		for _, word := range []string{"DM", "Canal de trabalho", "canal status", "acesso dar", "nesta thread"} {
			if strings.Contains(s, word) {
				t.Error(word)
			}
		}
		if !strings.Contains(s, "fila status") || !strings.Contains(s, "túnel abrir") {
			t.Error("menu incomplete")
		}
	}
	if _, out := c.ask("GET", "/api/state", nil); out["slack"] != false {
		t.Error("the page would show Slack")
	}
}
