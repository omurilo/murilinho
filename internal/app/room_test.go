package app

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"murilinho/internal/approval"
	"murilinho/internal/attachment"
	"murilinho/internal/base"
	"murilinho/internal/engine"
	"murilinho/internal/event"
	"murilinho/internal/history"
	"murilinho/internal/panel"
	"murilinho/internal/room"
	"murilinho/internal/slack"
)

const roomPass = "senha-de-teste" // ggignore

// roomCase is the whole path of the panel, without Slack and without an engine.
type roomCase struct {
	*testing.T
	r       Runtime
	h       http.Handler
	cookies []*http.Cookie
}

func roomFixture(t *testing.T) *roomCase {
	t.Helper()
	db, root, _ := panelFixture(t)
	if _, err := db.Exec("DELETE FROM jobs; UPDATE config SET value='claude' WHERE key='motor'"); err != nil {
		t.Fatal(err)
	}
	prevTeam, prevApp, prevLocal := event.Team, event.AppID, slack.Local
	event.Team, event.AppID = "TTEST", "ATEST"
	c := &roomCase{T: t, r: Runtime{Root: root, DB: db}}
	talk, done := c.r.openRoom()
	t.Cleanup(func() { done(); event.Team, event.AppID, slack.Local = prevTeam, prevApp, prevLocal })
	c.r.History = history.Loader(slack.Client{Root: root})
	page := panelProgram(root)
	page.Room, page.Click = talk, c.r.roomClick
	c.h = panel.Handler(page, root, db, 8765)
	c.ask("GET", "/", nil)
	return c
}

func (c *roomCase) ask(method, path string, in Event) (int, Event) {
	c.Helper()
	var r *http.Request
	if in == nil {
		r = httptest.NewRequest(method, "http://127.0.0.1:8765"+path, nil)
	} else {
		r = httptest.NewRequest(method, "http://127.0.0.1:8765"+path, strings.NewReader(base.JSON(in)))
		r.Header.Set("Origin", "http://127.0.0.1:8765")
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Murilinho-Review", "1")
	}
	for _, k := range c.cookies {
		r.AddCookie(k)
	}
	w := httptest.NewRecorder()
	c.h.ServeHTTP(w, r)
	for _, k := range w.Result().Cookies() {
		if !k.HttpOnly || k.SameSite != http.SameSiteStrictMode {
			c.Error("cookie exposed", k.Name)
		}
		c.cookies = append(c.cookies, k)
	}
	return w.Code, base.Parse(w.Body.String())
}

func (c *roomCase) login() {
	c.Helper()
	if err := room.SetPassword(c.r.DB, roomPass); err != nil {
		c.Fatal(err)
	}
	if code, out := c.ask("POST", "/api/talk", Event{"action": "login", "password": roomPass}); code != 200 {
		c.Fatal(code, out)
	}
}

func (c *roomCase) say(thread, text string) string {
	c.Helper()
	path := "/api/talk"
	if thread != "" {
		path += "/" + thread
	}
	code, out := c.ask("POST", path, Event{"action": "say", "text": text})
	if code != 200 {
		c.Fatal(code, out)
	}
	return out.Str("thread")
}

func (c *roomCase) deliver() {
	c.Helper()
	for range 10 {
		if ok, err := deliverOne(context.Background(), c.r.DB, (slack.Client{Root: c.r.Root}).Send, time.Now); err != nil {
			c.Fatal(err)
		} else if !ok {
			return
		}
	}
}

func (c *roomCase) messages(thread string) []Event {
	c.Helper()
	code, out := c.ask("GET", "/api/talk/"+thread, nil)
	if code != 200 {
		c.Fatal(code, out)
	}
	return base.Items(out["messages"])
}

// run executes the next request of the queue with the given answer.
func (c *roomCase) run(answer func(engine.Request) string) {
	c.Helper()
	var job *Job
	panelDo(c.T, c.r.DB, func(tx *sql.Tx) (err error) {
		job, err = claim(tx, float64(time.Now().Unix()+40))
		return err
	})
	if job == nil {
		c.Fatal("nothing to run")
	}
	c.r.Execute = func(_ context.Context, req engine.Request) (string, string, map[string]int, error) {
		return "s1", answer(req), nil, nil
	}
	if _, err := c.r.perform(context.Background(), *job); err != nil {
		c.Fatal(err)
	}
	if _, err := c.r.DB.Exec("UPDATE jobs SET status='ready' WHERE id=? AND status='running'", job.ID); err != nil {
		c.Fatal(err)
	}
}

// Nobody writes or reads without the login, and a wrong password does not open.
func TestRoomNeedsLogin(t *testing.T) {
	c := roomFixture(t)
	code, out := c.ask("GET", "/api/talk", nil)
	if code != 401 || out["password"] != false {
		t.Fatal(code, out)
	}
	if code, _ = c.ask("POST", "/api/talk", Event{"action": "login", "password": roomPass}); code != 409 {
		t.Fatal("login without a password", code)
	}
	if err := room.SetPassword(c.r.DB, "curta"); err == nil {
		t.Fatal("short password")
	}
	if err := room.SetPassword(c.r.DB, roomPass); err != nil {
		t.Fatal(err)
	}
	for _, in := range []Event{{"action": "say", "text": "oi"}, {"action": "click", "ts": "1", "button": "approval_grant", "value": "1"}, {"action": "login", "password": "outra-senha"}} { // ggignore
		if code, _ = c.ask("POST", "/api/talk", in); code == 200 {
			t.Fatal("accepted", in)
		}
	}
	var n int
	if c.r.DB.QueryRow("SELECT count(*) FROM jobs").Scan(&n) != nil || n != 0 {
		t.Fatal("request without login", n)
	}
	var stored string
	if c.r.DB.QueryRow("SELECT group_concat(value) FROM config").Scan(&stored) != nil || strings.Contains(stored, roomPass) {
		t.Fatal("the password was stored")
	}
	c.login()
	if code, _ = c.ask("GET", "/api/talk", nil); code != 200 {
		t.Fatal(code)
	}
	// A new password ends the sessions.
	if err := room.SetPassword(c.r.DB, roomPass+"-nova"); err != nil {
		t.Fatal(err)
	}
	if code, _ = c.ask("GET", "/api/talk", nil); code != 401 {
		t.Fatal("old session", code)
	}
}

// A request written in the panel runs, is answered in the same conversation and
// keeps its history for the next one.
func TestRoomRequest(t *testing.T) {
	c := roomFixture(t)
	c.login()
	thread := c.say("", "qual a versão do serviço?")
	c.run(func(req engine.Request) string {
		if !strings.Contains(req.Prompt, "qual a versão do serviço?") {
			t.Error("prompt")
		}
		return "É a **2.1**."
	})
	c.deliver()
	if m := c.messages(thread); len(m) != 2 || m[0]["mine"] != true || m[1]["mine"] != false || m[1].Str("text") != "É a **2.1**." {
		t.Fatal(m)
	}
	if c.say(thread, "fila status") != thread {
		t.Fatal("another thread")
	}
	panelDo(t, c.r.DB, func(tx *sql.Tx) error { _, err := claim(tx, float64(time.Now().Unix()+40)); return err })
	c.deliver()
	if m := c.messages(thread); len(m) != 4 || !strings.Contains(m[3].Str("text"), "Motor: claude") {
		t.Fatal(m)
	}
	_, out := c.ask("GET", "/api/talk", nil)
	if list := base.Items(out["threads"]); len(list) != 1 || list[0].Str("title") != "qual a versão do serviço?" {
		t.Fatal(list)
	}
	if code, _ := c.ask("POST", "/api/talk/1700000000.000001", Event{"action": "say", "text": "oi"}); code != 409 {
		t.Fatal("unknown conversation", code)
	}
}

// The approval appears in the conversation, and only its own button decides.
func TestRoomApproval(t *testing.T) {
	for _, button := range []string{"grant", "deny"} {
		t.Run(button, func(t *testing.T) {
			c := roomFixture(t)
			c.login()
			thread := c.say("", "apaga a pasta velha")
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			c.run(func(engine.Request) string {
				var job, run int64
				if err := c.r.DB.QueryRow("SELECT job_id,id FROM job_runs").Scan(&job, &run); err != nil {
					t.Fatal(err)
				}
				if _, err := c.r.DB.Exec("UPDATE jobs SET status='running' WHERE id=?", job); err != nil {
					t.Fatal(err)
				}
				done := make(chan bool, 1)
				go func() {
					done <- approval.Ask(ctx, c.r.DB, job, run, engine.ClaudeTool, Event{"cwd": "/tmp", "tool_name": "Bash", "tool_use_id": "a", "input": Event{"command": "rm -r velha"}})
				}()
				var ask Event
				for ask == nil {
					if ctx.Err() != nil {
						t.Fatal("no approval")
					}
					time.Sleep(20 * time.Millisecond)
					c.deliver()
					for _, m := range c.messages(thread) {
						if strings.Contains(base.JSON(m["blocks"]), "approval_grant") {
							ask = m
						}
					}
				}
				if _, out := c.ask("GET", "/api/state", nil); base.Items(out["approvals"])[0].Str("permalink") != "#talk-"+thread {
					t.Error("link to the decision", out["approvals"])
				}
				var aid int64
				if err := c.r.DB.QueryRow("SELECT id FROM task_authorizations").Scan(&aid); err != nil {
					t.Fatal(err)
				}
				click := func(ts, action, value string) int {
					code, _ := c.ask("POST", "/api/talk", Event{"action": "click", "ts": ts, "button": action, "value": value})
					return code
				}
				if click(thread, "approval_grant", fmt.Sprint(aid)) != 409 || click(ask.Str("ts"), "approval_grant", "99") != 409 {
					t.Error("a button that is not there")
				}
				if code := click(ask.Str("ts"), "approval_"+button, fmt.Sprint(aid)); code != 200 {
					t.Error(code)
				}
				if got := <-done; got != (button == "grant") {
					t.Error("decision", got)
				}
				for _, m := range c.messages(thread) {
					if strings.Contains(base.JSON(m["blocks"]), "approval_grant") {
						t.Error("the buttons stayed")
					}
				}
				return "feito"
			})
		})
	}
}

// A file of the answer is downloaded, never shown as a page.
func TestRoomFile(t *testing.T) {
	c := roomFixture(t)
	c.login()
	thread := c.say("", "gera o relatório")
	c.run(func(req engine.Request) string {
		var job int64
		_ = c.r.DB.QueryRow("SELECT max(id) FROM jobs").Scan(&job)
		_, out := attachment.Folders(c.r.Root, job)
		if err := os.MkdirAll(out, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(out, "relatório.html"), []byte("<script>1</script>"), 0600); err != nil {
			t.Fatal(err)
		}
		return "Pronto."
	})
	c.deliver()
	if err := attachment.Send(context.Background(), c.r.DB, (slack.Client{Root: c.r.Root}).Do); err != nil {
		t.Fatal(err)
	}
	m := c.messages(thread)
	last := m[len(m)-1]
	if last["file"] == nil {
		t.Fatal(m)
	}
	path := "/api/talk/files/" + strings.TrimSuffix(base.JSON(last["file"]), ".0")
	r := httptest.NewRequest("GET", "http://127.0.0.1:8765"+path, nil)
	for _, k := range c.cookies {
		r.AddCookie(k)
	}
	w := httptest.NewRecorder()
	c.h.ServeHTTP(w, r)
	if w.Code != 200 || w.Body.String() != "<script>1</script>" || w.Header().Get("Content-Type") != "application/octet-stream" || !strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment") {
		t.Fatal(w.Code, w.Header())
	}
	w = httptest.NewRecorder()
	c.h.ServeHTTP(w, httptest.NewRequest("GET", "http://127.0.0.1:8765"+path, nil))
	if w.Code != 401 {
		t.Fatal("file without login", w.Code)
	}
}
