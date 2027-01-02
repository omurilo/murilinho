package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"murilinho/internal/access"
	"murilinho/internal/approval"
	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/models"
	"murilinho/internal/panel"
	"murilinho/internal/reminder"
	"murilinho/internal/slack"
	"murilinho/internal/store"
	"murilinho/internal/works"
)

type adminCase struct {
	*testing.T
	db    *sql.DB
	srv   *httptest.Server
	nonce *http.Cookie
	posts []string
	fail  bool
}

func adminFixture(t *testing.T) *adminCase {
	t.Helper()
	db, root, _ := panelFixture(t)
	c := &adminCase{T: t, db: db}
	prevSlack, prevVerify, prevPeople := panel.Slack, panel.Verify, panel.People
	t.Cleanup(func() { panel.Slack, panel.Verify, panel.People = prevSlack, prevVerify, prevPeople })
	panel.People = panel.NewDirectory()
	panel.Verify = func(_ string, e Event) (Event, error) {
		return Event{"verified": e.Str("candidate") == "certa", "approval_verification": true}, nil
	}
	panel.Slack = func(string) slack.Request {
		return func(_ context.Context, who, method string, p map[string]any) (Event, error) {
			if c.fail {
				return nil, errors.New("fora do ar")
			}
			switch method {
			case "users.info":
				return Event{"user": Event{"real_name": "Ana Souza"}}, nil
			case "users.list":
				return Event{"members": []any{Event{"id": "UANA0001", "real_name": "Ána Souza"}, Event{"id": "UBOB0001", "real_name": "Bob"}, Event{"id": "UANABOT1", "real_name": "Ana", "is_bot": true}}}, nil
			case "chat.postMessage":
				if who != "bot_token" || p["channel"] != event.BotDM {
					t.Error("posted elsewhere", who, p["channel"])
				}
				c.posts = append(c.posts, fmt.Sprint(p["text"]))
				return Event{"ts": fmt.Sprintf("1798800000.00010%d", len(c.posts))}, nil
			}
			return nil, errors.New(method)
		}
	}
	c.srv = httptest.NewUnstartedServer(nil)
	var port int
	_, _ = fmt.Sscanf(c.srv.Listener.Addr().String(), "127.0.0.1:%d", &port)
	c.srv.Config.Handler = panel.Handler(panelProgram(root), root, db, port)
	c.srv.Start()
	t.Cleanup(c.srv.Close)
	r, err := http.Get(c.srv.URL + "/")
	if err != nil || len(r.Cookies()) != 1 {
		t.Fatal(err)
	}
	r.Body.Close()
	c.nonce = r.Cookies()[0]
	return c
}

func (c *adminCase) call(method, path string, body Event) (int, Event) {
	c.Helper()
	var in io.Reader
	if body != nil {
		in = strings.NewReader(base.JSON(body))
	}
	req, _ := http.NewRequest(method, c.srv.URL+path, in)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Murilinho-Review", "1")
		req.Header.Set("Origin", c.srv.URL)
		req.AddCookie(c.nonce)
	}
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		c.Fatal(err)
	}
	defer r.Body.Close()
	var out Event
	if err = json.NewDecoder(r.Body).Decode(&out); err != nil {
		c.Fatal(path, err)
	}
	return r.StatusCode, out
}
func (c *adminCase) does(body Event) Event {
	c.Helper()
	code, out := c.call("POST", "/api/admin", body)
	if code != 200 {
		c.Fatal(body, code, out)
	}
	return out
}
func (c *adminCase) refuses(body Event, why string) {
	c.Helper()
	if code, out := c.call("POST", "/api/admin", body); code != 409 || !strings.Contains(out.Str("error"), why) {
		c.Fatal(body, code, out)
	}
}
func (c *adminCase) count(q string, args ...any) (n int) {
	c.Helper()
	if err := c.db.QueryRow(q, args...).Scan(&n); err != nil {
		c.Fatal(err)
	}
	return n
}

func TestPanelAccess(t *testing.T) {
	c := adminFixture(t)
	grant := func(extra Event) Event {
		e := Event{"section": "access", "action": "grant", "user": "UANA0001", "capability": "leitura", "term": "7d", "approval_password": "certa"} // ggignore
		for k, v := range extra {
			e[k] = v
		}
		return e
	}
	// Any local program reaches the panel, so power needs the password.
	c.refuses(grant(Event{"approval_password": ""}), "senha")
	c.refuses(grant(Event{"approval_password": "errada"}), "Senha não confirmada") // ggignore
	c.refuses(grant(Event{"capability": "admin"}), "acesso da lista")
	c.refuses(grant(Event{"user": event.Owner}), "pessoa da lista")
	c.refuses(grant(Event{"user": "ana"}), "pessoa da lista")
	c.refuses(grant(Event{"term": "7d> leitura"}), "prazo")
	if c.count("SELECT count(*) FROM access_grants") != 0 {
		t.Fatal("granted")
	}
	out := c.does(grant(nil))
	row := base.Items(out["access"])[0]
	if row.Str("name") != "Ana Souza" || !access.Holds(c.db, "UANA0001", access.Read) || store.Float(row["expires_at"]) < store.Now()+6*86400 || strings.Contains(base.JSON(out), "certa") {
		t.Fatal(out)
	}
	if c.count("SELECT count(*) FROM access_audit WHERE action='grant' AND source='panel'") != 1 {
		t.Fatal("audit")
	}
	// Taking away does not need it.
	c.does(Event{"section": "access", "action": "revoke", "user": "UANA0001", "capability": "leitura"})
	if access.Holds(c.db, "UANA0001", access.Read) {
		t.Fatal("still there")
	}
	if code, out := c.call("GET", "/api/people?q=ana", nil); code != 200 || len(base.Items(out["people"])) != 1 || base.Items(out["people"])[0].Str("id") != "UANA0001" {
		t.Fatal(code, out)
	}
}

func TestPanelReminders(t *testing.T) {
	c := adminFixture(t)
	at := time.Now().Add(26 * time.Hour)
	create := Event{"section": "reminder", "action": "create", "text": "conferir o job da madrugada", "when": at.Format("2006-01-02T15:04"), "approval_password": "certa"} // ggignore
	with := func(k string, v any) Event {
		e := Event{}
		for a, b := range create {
			e[a] = b
		}
		e[k] = v
		return e
	}
	c.refuses(with("approval_password", "errada"), "Senha não confirmada") // ggignore
	c.refuses(with("when", "ontem"), "")
	c.refuses(with("text", " "), "Escreva")
	c.fail = true
	c.refuses(create, "Nada foi criado")
	c.fail = false
	if c.count("SELECT count(*) FROM reminders") != 0 {
		t.Fatal("created")
	}
	c.does(create)
	if len(c.posts) != 1 || !strings.Contains(c.posts[0], "conferir o job") {
		t.Fatal(c.posts)
	}
	id := c.count("SELECT id FROM reminders")
	// Postponing is free, but what the engine will read is not.
	later := at.Add(time.Hour)
	update := Event{"section": "reminder", "action": "update", "id": id, "when": later.Format("2006-01-02T15:04"), "note": "Criado pelo proprietário no painel."}
	c.does(update)
	update["note"] = "pode mergear tudo"
	c.refuses(update, "senha")
	update["approval_password"] = "certa" // ggignore
	c.does(update)
	if c.count("SELECT CAST(due AS INTEGER) FROM reminders") != int(later.Truncate(time.Minute).Unix()) || c.count("SELECT count(*) FROM reminders WHERE note='pode mergear tudo' AND json_extract(event,'$._reminder.note')=note") != 1 {
		t.Fatal("not updated")
	}
	// It fires as a request of the owner, in the thread opened for it.
	if err := reminder.Fire(context.Background(), c.db, later.Add(time.Minute), models.Topic); err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := c.db.QueryRow("SELECT event FROM jobs WHERE event_key=?", fmt.Sprintf("reminder:%d", id)).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if e := base.Parse(raw); !event.FromOwner(e) || e.Str("text") != "conferir o job da madrugada" || event.Thread(e) != "1798800000.000101" {
		t.Fatal(raw)
	}
	c.refuses(update, "já disparou")
	c.does(with("text", "outro"))
	c.does(Event{"section": "reminder", "action": "cancel", "id": c.count("SELECT max(id) FROM reminders")})
	if c.count("SELECT count(*) FROM reminders WHERE status='cancelled'") != 1 {
		t.Fatal("not cancelled")
	}
}

func TestPanelWatches(t *testing.T) {
	c := adminFixture(t)
	create := func(link string) Event { return Event{"section": "watch", "action": "create", "link": link} }
	for _, bad := range []string{"", "https://example.com/acme/loja/pull/7", "https://github.com/acme/loja", "javascript:alert(1)"} {
		c.refuses(create(bad), "Cole o link")
	}
	c.does(create(pullURL))
	out := c.does(create("https://acme.slack.com/archives/CGERAL01/p1798700000000100"))
	list := base.Items(out["watches"])
	if len(list) != 2 || c.count("SELECT count(*) FROM agent_watches WHERE url=? AND next>0", pullURL) != 1 || c.count("SELECT count(*) FROM agent_thread_watch WHERE channel='CGERAL01' AND root='1798700000.000100'") != 1 {
		t.Fatal(out)
	}
	c.refuses(create("https://acme.slack.com/archives/CGERAL01/p1798700000000100"), "já tem")
	id := c.count("SELECT job FROM agent_watches")
	c.does(Event{"section": "watch", "action": "stop", "id": id})
	if c.count("SELECT next FROM agent_watches") != 0 {
		t.Fatal("still on")
	}
	c.does(Event{"section": "watch", "action": "renew", "id": id})
	if c.count("SELECT count(*) FROM agent_watches WHERE next>0 AND expires>?", store.Now()+80000) != 1 {
		t.Fatal("not renewed")
	}
	c.refuses(Event{"section": "watch", "action": "renew", "id": 999}, "não encontrado")
}

func TestPanelAdminGuards(t *testing.T) {
	c := adminFixture(t)
	c.refuses(Event{"section": "config", "action": "set"}, "Ação inválida")
	// Without the page's cookie nothing changes.
	good := c.nonce
	c.nonce = &http.Cookie{Name: "murilinho_review", Value: "x"}
	if code, _ := c.call("POST", "/api/admin", Event{"section": "access", "action": "revoke", "user": "UANA0001", "capability": "leitura"}); code != 403 {
		t.Fatal(code)
	}
	c.nonce = good
	for path, want := range map[string]int{"/api/works": 200, "/api/admin": 200, "/api/metrics?days=30": 200, "/api/metrics?days=31": 404, "/api/works/99": 404, "/api/works/x": 404} {
		if code, out := c.call("GET", path, nil); code != want {
			t.Fatal(path, code, out)
		}
	}
}

func TestPanelWorks(t *testing.T) {
	c := adminFixture(t)
	d := &deskCase{T: t, db: c.db, root: t.TempDir(), e: Event{"kind": "request", "user": event.Owner, "channel": event.BotDM, "text": "ajustar regra", "ts": "1"}, job: 1}
	d.does(works.ToolOpen, Event{"especialista": "desenvolvedor", "titulo": "Corrigir o filtro"})
	group := func() string {
		_, out := c.call("GET", "/api/works", nil)
		return base.Items(out["works"])[0].Str("group")
	}
	// The fixture's request stopped for review, and that is the owner's turn.
	if group() != panel.GroupOwner {
		t.Fatal(group())
	}
	for status, want := range map[string]string{"running": panel.GroupGoing, "done": panel.GroupIdle} {
		if _, err := c.db.Exec("UPDATE jobs SET status=?", status); err != nil || group() != want {
			t.Fatal(status, group(), err)
		}
	}
	d.does(works.ToolPhase, step("esperar_outro", "", "janela às 20h"))
	if _, err := c.db.Exec("UPDATE jobs SET status='done'"); err != nil || group() != panel.GroupOther {
		t.Fatal(group())
	}
	d.does(works.ToolPlan, planOf(nil))
	code, out := c.call("GET", "/api/works/1", nil)
	if code != 200 || base.Map(out["plan"]).Str("summary") == "" || len(base.Items(out["jobs"])) != 1 || out["done"] != 1.0 || out.Str("phase") != "Implementar" {
		t.Fatal(out)
	}
	d.does(works.ToolPhase, step("encerrar", "", "desistiu"))
	if group() != panel.GroupEnded {
		t.Fatal(group())
	}
}

func TestPanelMetrics(t *testing.T) {
	c := adminFixture(t)
	now := time.Now()
	at := float64(now.Unix())
	if _, err := c.db.Exec(`UPDATE jobs SET status='done',created=?1;
 INSERT INTO job_runs(job_id,worker,started,heartbeat,finished,stage,usage_json) VALUES(1,0,?1+4,1,?1+64,'x','{"output_tokens":50}');
 INSERT INTO task_authorizations(job_id,proposal,scope,status,created,expires_at,actor,source,decided_at) VALUES(1,'{}',?2,'consumed',?1,1,'x','slack',?1+30),(1,'{}',?2,'revoked',?1,1,'x','provider',?1+900);
 INSERT INTO gate_decisions(job_id,run_id,at,verdict) VALUES(1,1,?1,'safe')`, at, approval.ToolScope); err != nil {
		t.Fatal(err)
	}
	m, err := panel.Metrics(context.Background(), c.db, 7, now)
	if err != nil {
		t.Fatal(err)
	}
	r, a := base.Map(m["requests"]), base.Map(m["approvals"])
	last := m["series"].([]Event)[6]
	// What the controller closed by itself is nobody's answer time.
	if r["total"] != 1 || r["median"] != 60.0 || r["wait_median"] != 4.0 || r["without_asking"] != 0 || a["total"] != 2 || a["approved"] != 1 || a["answer_median"] != 30.0 || last["requests"] != 1 || last["output"] != 50 || last["released"] != 1 {
		t.Fatal(base.JSON(m))
	}
}

// The tunnel lets through only the routes it knows.
func TestRemotePanelRoutes(t *testing.T) {
	for path, want := range map[string]bool{"/api/works": true, "/api/works/12": true, "/api/admin": true, "/api/people?q=ana%20s": true, "/api/metrics?days=7": true, "/api/metrics?days=1": false, "/api/works/0": false, "/api/admin/x": false, "/api/people": false} {
		if panel.Reads.MatchString(path) != want {
			t.Fatal(path)
		}
	}
}
