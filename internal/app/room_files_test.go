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

	"murilinho/internal/attachment"
	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/panel"
	"murilinho/internal/room"
	"murilinho/internal/slack"
)

func (c *roomCase) upload(content string, change func(*http.Request)) (int, Event) {
	c.Helper()
	r := httptest.NewRequest("POST", "http://127.0.0.1:8765"+panel.UploadRoute, strings.NewReader(content))
	r.Header.Set("Origin", "http://127.0.0.1:8765")
	r.Header.Set("Content-Type", "application/octet-stream")
	r.Header.Set("X-Murilinho-Review", "1")
	for _, k := range c.cookies {
		r.AddCookie(k)
	}
	if change != nil {
		change(r)
	}
	w := httptest.NewRecorder()
	c.h.ServeHTTP(w, r)
	return w.Code, base.Parse(w.Body.String())
}

func TestRoomReceivesFiles(t *testing.T) {
	c := roomFixture(t)
	if code, _ := c.upload("x", nil); code != 401 {
		t.Fatal("upload without login", code)
	}
	c.login()
	for name, change := range map[string]func(*http.Request){
		"origin": func(r *http.Request) { r.Header.Set("Origin", "http://example.com") },
		"header": func(r *http.Request) { r.Header.Del("X-Murilinho-Review") },
		"form":   func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") },
		"size":   func(r *http.Request) { r.ContentLength = room.MaxUpload + 1 },
		"empty":  func(r *http.Request) { r.ContentLength = 0 },
		"method": func(r *http.Request) { r.Method = "PUT" },
	} {
		if code, out := c.upload("x", change); code == 200 {
			t.Error(name, out)
		}
	}
	code, sent := c.upload("a,b\n1,2\n", nil)
	if code != 200 || sent.Str("id") == "" {
		t.Fatal(code, sent)
	}
	file := Event{"id": sent.Str("id"), "name": "../../vendas de março.csv"}
	for _, bad := range []Event{{"id": "../engine.sqlite3"}, {"id": "painel-" + strings.Repeat("0", 32)}, {"id": "F123"}} {
		if code, _ := c.ask("POST", "/api/talk", Event{"action": "say", "text": "lê", "files": []Event{bad}}); code != 409 {
			t.Error(bad, code)
		}
	}
	// A message may have only the file.
	code, out := c.ask("POST", "/api/talk", Event{"action": "say", "text": "", "files": []Event{file}})
	if code != 200 {
		t.Fatal(code, out)
	}
	thread := out.Str("thread")
	if code, _ := c.ask("POST", "/api/talk", Event{"action": "say", "text": "de novo", "files": []Event{file}}); code != 409 {
		t.Error("the same attachment in two messages", code)
	}
	_, got := c.ask("GET", "/api/talk/"+thread, nil)
	files := base.Items(base.Items(got["messages"])[0]["files"])
	if len(files) != 1 || files[0].Str("name") != "....vendas de março.csv" {
		t.Fatal(files)
	}
	if _, list := c.ask("GET", "/api/talk", nil); !strings.Contains(base.Items(list["threads"])[0].Str("title"), "vendas de março") {
		t.Error(list)
	}

	var raw, status string
	if err := c.r.DB.QueryRow("SELECT event,status FROM jobs").Scan(&raw, &status); err != nil || status != "pending" {
		t.Fatal(err, status)
	}
	e := base.Parse(raw)
	rows, err := slack.Local("", event.Room)(context.Background(), "bot_token", "conversations.replies", Event{"channel": event.Room, "ts": thread})
	if err != nil || len(base.Items(base.Items(rows["messages"])[0]["files"])) != 1 {
		t.Fatal(rows, err)
	}
	api := func(context.Context, string, string, map[string]any) (Event, error) {
		t.Error("asked Slack for a file of the panel")
		return nil, nil
	}
	ready, err := attachment.Download(context.Background(), slack.Client{Root: c.r.Root}, api, 7, attachment.Collect(e, base.Items(rows["messages"])))
	if err != nil || len(ready) != 1 || ready[0].Has("error") {
		t.Fatal(ready, err)
	}
	if data, err := os.ReadFile(ready[0].Str("path")); err != nil || string(data) != "a,b\n1,2\n" {
		t.Fatal(string(data), err)
	}

	// The attachment stays while a request needs it, and then expires.
	path := room.UploadPath(attachment.Uploads(c.r.Root), file.Str("id"))
	later := time.Now().Add(attachment.Lifetime + time.Hour)
	if err := attachment.Clean(c.r.DB, c.r.Root, later); err != nil || !base.Exists(path) {
		t.Fatal("deleted before use", err)
	}
	if _, err := c.r.DB.Exec("UPDATE jobs SET status='done'"); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(filepath.Dir(path), "outro.txt")
	if err := os.WriteFile(other, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := attachment.Clean(c.r.DB, c.r.Root, later); err != nil || base.Exists(path) || !base.Exists(other) {
		t.Fatal("cleaning", err)
	}
	ready, err = attachment.Download(context.Background(), slack.Client{Root: c.r.Root}, api, 8, []Event{file})
	if err != nil || !strings.Contains(ready[0].Str("error"), "anexe de novo") {
		t.Fatal(ready, err)
	}
}

func TestRoomOrganizesThreads(t *testing.T) {
	c := roomFixture(t)
	c.login()
	first := c.say("", "Revisão da fatura")
	second := c.say("", "deploy do carrinho")
	list := func(in Event) (out []string) {
		t.Helper()
		method := "POST"
		if in == nil {
			method = "GET"
		}
		code, got := c.ask(method, "/api/talk", in)
		if code != 200 {
			t.Fatal(code, got)
		}
		for _, t := range base.Items(got["threads"]) {
			out = append(out, t.Str("title"))
		}
		return
	}
	arrange := func(thread, what, title string, want int) {
		t.Helper()
		if code, out := c.ask("POST", "/api/talk/"+thread, Event{"action": "arrange", "what": what, "title": title}); code != want {
			t.Fatal(what, code, out)
		}
	}
	check := func(got []string, want ...string) {
		t.Helper()
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("got %q want %q", got, want)
		}
	}
	check(list(nil), "deploy do carrinho", "Revisão da fatura")
	arrange(first, "pin", "", 200)
	check(list(nil), "Revisão da fatura", "deploy do carrinho")
	arrange(first, "rename", "  Fatura   de março ", 200)
	check(list(Event{"action": "find", "text": "MARCO"}), "Fatura de março")
	check(list(Event{"action": "find", "text": "revisao"}), "Fatura de março")
	arrange(first, "rename", "", 200)
	arrange(second, "archive", "", 200)
	check(list(nil), "Revisão da fatura")
	check(list(Event{"action": "find", "archived": true}), "deploy do carrinho")
	check(list(Event{"action": "find", "text": "carrinho"}), "deploy do carrinho")
	c.say(second, "e agora?")
	check(list(nil), "Revisão da fatura", "deploy do carrinho")
	arrange(second, "archive", "", 200)
	arrange(second, "unarchive", "", 200)
	arrange(first, "unpin", "", 200)
	check(list(nil), "deploy do carrinho", "Revisão da fatura")
	arrange(first, "delete", "", 409)
	arrange("1700000000.000001", "pin", "", 409)
	arrange(first, "rename", strings.Repeat("a", 121), 409)
}
