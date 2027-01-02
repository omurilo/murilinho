package app

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"murilinho/internal/base"
	"murilinho/internal/rules"
	"murilinho/internal/slack"
	"murilinho/internal/store"
)

func panelFixture(t *testing.T) (*sql.DB, string, Event) {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err = initDB(db); err != nil {
		t.Fatal(err)
	}
	e := Event{"kind": "request", "user": owner, "channel": botDM, "text": "ajustar regra", "ts": "1"}
	if _, err = db.Exec("INSERT INTO jobs(id,event_key,event,kind,conversation,status,motor,created,updated) VALUES(1,?,?,'request',?,'needs_review','codex',?,?)", eventKey(e), base.JSON(e), eventConversation(e), store.Now(), store.Now()); err != nil {
		t.Fatal(err)
	}
	return db, dir, e
}
func panelDo(t *testing.T, db *sql.DB, fn func(tx *sql.Tx) error) {
	t.Helper()
	if err := store.Tx(db, fn); err != nil {
		t.Fatal(err)
	}
}
func TestPanelAuthorizedResume(t *testing.T) {
	db, dir, e := panelFixture(t)
	d, err := panelMutate(context.Background(), db, dir, 1, Event{"action": "authorization_propose", "authorization_version": 0, "proposal": "Atualizar a regra local de contexto.", "ttl_minutes": 15})
	if err != nil || d["authorization_version"] != int64(1) {
		t.Fatal(err)
	}
	if _, err = db.Exec("INSERT INTO history_acceptance VALUES(1,?)", store.Now()); err != nil {
		t.Fatal(err)
	}
	e["text"] = "autorizar #1 #1"
	panelDo(t, db, func(tx *sql.Tx) error {
		for _, key := range []string{"bot_id", "files", "edited", "attachments", "subtype"} {
			e[key] = "blocked"
			msg, err := slackDecision(tx, e, key)
			if err != nil || !strings.Contains(msg, "recusada") {
				t.Fatal(key, msg, err)
			}
			delete(e, key)
		}
		msg, err := slackDecision(tx, e, "first")
		if err != nil || !strings.Contains(msg, "enfileirada") {
			t.Fatal(msg, err)
		}
		msg, err = slackDecision(tx, e, "first")
		if err != nil || strings.Contains(msg, "enfileirada") {
			t.Fatal("aprovação repetida", err)
		}
		return nil
	})
	d, err = panelDetails(db, dir, 1)
	if err != nil || d["status"] != "pending" || d["history_reviewed"] != true {
		t.Fatal(err, d["status"])
	}
	panelDo(t, db, func(tx *sql.Tx) error {
		if _, err := tx.Exec("UPDATE jobs SET status='running'; INSERT INTO job_runs(id,job_id,worker,started,heartbeat,stage) VALUES(3,1,0,1,1,'teste')"); err != nil {
			return err
		}
		if _, err := consumeGrant(tx, 1, 4); err == nil {
			t.Fatal("execução incorreta")
		}
		msg, err := consumeGrant(tx, 1, 3)
		if err != nil || !strings.Contains(msg, "AUTORIZACAO_HUMANA_POR_PEDIDO=") {
			t.Fatal("autorização ausente", err)
		}
		if _, err = consumeGrant(tx, 1, 3); err == nil {
			t.Fatal("autorização repetida")
		}
		return nil
	})
}
func TestPanelBlockedResume(t *testing.T) {
	db, dir, e := panelFixture(t)
	panelDo(t, db, func(tx *sql.Tx) error {
		if _, err := proposeGrant(tx, 1, "Atualizar regra de contexto", 15, 0, ""); err != nil {
			return err
		}
		e["text"] = "autorizar #1 #1"
		msg, err := slackDecision(tx, e, "first")
		if err != nil || !strings.Contains(msg, "aceite") {
			t.Fatal(msg, err)
		}
		return nil
	})
	d, err := panelDetails(db, dir, 1)
	if err != nil || d["status"] != "needs_review" || d["history_reviewed"] != false {
		t.Fatal(err)
	}
	panelDo(t, db, func(tx *sql.Tx) error { return recordGuardFailure(tx, 1, 1, "provider:unavailable") })
	d, err = panelMutate(context.Background(), db, dir, 1, Event{"action": "resume", "version": 0, "reviewed": true})
	if err != nil || d["status"] != "pending" {
		t.Fatal(err)
	}
	panelDo(t, db, func(tx *sql.Tx) error {
		if _, err := tx.Exec("UPDATE jobs SET status='needs_review'"); err != nil {
			return err
		}
		return recordGuardFailure(tx, 1, 2, "provider:unavailable")
	})
	if _, err = panelMutate(context.Background(), db, dir, 1, Event{"action": "resume", "version": 1, "reviewed": true}); err == nil {
		t.Fatal("falha repetida foi aceita")
	}
	d, err = panelMutate(context.Background(), db, dir, 1, Event{"action": "record_resolution", "version": 1, "resolution_evidence": map[string]any{"change": "O serviço foi restaurado", "observed": "Conexão confirmada pelo painel"}})
	if err != nil || d["can_resume"] != true || d["status"] != "needs_review" {
		t.Fatal(err)
	}
	if _, err = panelMutate(context.Background(), db, dir, 1, Event{"action": "resume", "version": 1, "reviewed": true}); err == nil {
		t.Fatal("versão obsoleta")
	}
}
func TestPanelSecurity(t *testing.T) {
	db, root, _ := panelFixture(t)
	h := panelHandler(root, db, 8765)
	url := "http://127.0.0.1:8765"
	var c *http.Cookie
	for _, path := range []string{"/", "/api/state", "/api/jobs/1", "/api/jobs/1/review"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", url+path, nil))
		if w.Code != 200 {
			t.Fatal(path, w.Code, w.Body.String())
		}
		if path == "/" {
			c = w.Result().Cookies()[0]
		}
	}
	for _, tt := range []struct {
		origin string
		cookie bool
		want   int
	}{{"https://other.invalid", true, 403}, {url, false, 403}, {url, true, 200}, {url, true, 409}} {
		r := httptest.NewRequest("POST", url+"/api/settings/parallelism", strings.NewReader(`{"expected_workers":8,"workers":16}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", tt.origin)
		r.Header.Set("X-Murilinho-Review", "1")
		if tt.cookie {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tt.want {
			t.Fatal(tt.want, w.Code, w.Body.String())
		}
	}
}
func TestPanelRemoteGate(t *testing.T) {
	g := &remoteGate{host: "unit.invalid", pass: "fixture", sessions: map[string]time.Time{}} // ggignore
	for i := 0; i < 10; i++ {
		body := "password=wrong" // ggignore
		want := 401
		if i == 0 {
			body = "password=fixture&next=%23job-33" // ggignore
			want = 303
		}
		if i == 9 {
			want = 429
		}
		r := httptest.NewRequest("POST", "https://unit.invalid/_login", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", "https://unit.invalid")
		w := httptest.NewRecorder()
		g.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatal(i, w.Code, want)
		}
		if i == 0 {
			c := w.Result().Cookies()[0]
			if !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || w.Header().Get("Location") != "/#job-33" {
				t.Fatal("cookie ou redirecionamento incorreto")
			}
		}
	}
}
func TestPanelNativeApproval(t *testing.T) {
	db, _, e := panelFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	if _, err := db.Exec("UPDATE jobs SET status='running'; INSERT INTO job_runs(id,job_id,worker,started,heartbeat,stage) VALUES(2,1,0,1,1,'teste')"); err != nil {
		t.Fatal(err)
	}
	method := "item/commandExecution/requestApproval"
	if nativeApproval(ctx, db, 1, 2, method, Event{"command": " ", "cwd": "/tmp"}) {
		t.Fatal("proposta vazia")
	}
	done := make(chan bool, 1)
	go func() { done <- nativeApproval(ctx, db, 1, 2, method, Event{"command": "ls -la", "cwd": "/tmp"}) }()
	var aid int64
	for db.QueryRow("SELECT id FROM task_authorizations WHERE provider_run_id=2").Scan(&aid) != nil {
		select {
		case <-ctx.Done():
			t.Fatal("proposta ausente")
		case <-time.After(10 * time.Millisecond):
		}
	}
	panelDo(t, db, func(tx *sql.Tx) error {
		e["text"] = fmt.Sprintf("autorizar #1 #%d", aid)
		msg, err := slackDecision(tx, e, "native")
		if !strings.Contains(msg, "granted") {
			t.Fatal(msg)
		}
		return err
	})
	if !<-done {
		t.Fatal("aprovação não consumida")
	}
	var stage string
	if err := db.QueryRow("SELECT stage FROM job_runs WHERE id=2").Scan(&stage); err != nil || stage != fmt.Sprintf("Ferramenta autorizada #%d", aid) {
		t.Fatal("etapa após consumo", stage, err)
	}
	var count int
	if err := db.QueryRow("SELECT count(*) FROM task_authorizations WHERE status='consumed' AND consumed_run_id=2").Scan(&count); err != nil || count != 1 {
		t.Fatal(err, count)
	}
}

func TestPanelLegacyMPIM(t *testing.T) {
	db, dir, e := panelFixture(t)
	e["channel"] = "GPRIVATE"
	e["_personal_dm"] = true
	e["thread_ts"] = "0.1"
	delete(e, "user")
	if _, err := db.Exec("UPDATE jobs SET event=? WHERE id=1", base.JSON(e)); err != nil {
		t.Fatal(err)
	}
	msg := Event{"user": owner, "ts": "0.1"}
	call := func(_ context.Context, method string, p map[string]any) (Event, error) {
		if method != "conversations.replies" || p["channel"] != "GPRIVATE" || p["oldest"] != "1" || p["latest"] != "1" || p["limit"] != 1 || p["ts"] != "0.1" || p["inclusive"] != true {
			t.Fatal("consulta fora da mensagem autorizada")
		}
		return Event{"ok": true, "messages": []Event{msg}}, nil
	}
	if verifyPanelOwner(context.Background(), db, 1, call) == nil {
		t.Fatal("aceitou outro horário")
	}
	msg["ts"] = "1"
	msg["bot_id"] = "BOT"
	if verifyPanelOwner(context.Background(), db, 1, call) == nil {
		t.Fatal("aceitou robô")
	}
	delete(msg, "bot_id")
	if err := verifyPanelOwner(context.Background(), db, 1, call); err != nil {
		t.Fatal(err)
	}
	d, err := panelDetails(db, dir, 1)
	if err != nil || d["user_dm_access"] != true || d["authorization_can_propose"] != true {
		t.Fatal("MPIM não reconhecida", err)
	}
}

func TestPanelMissingJob(t *testing.T) {
	db, dir, _ := panelFixture(t)
	h := panelHandler(dir, db, 8765)
	for _, suffix := range []string{"", "/review"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "http://localhost:8765/api/jobs/999"+suffix, nil))
		if w.Code != 404 {
			t.Fatal(w.Code)
		}
	}
}

func TestCustomAuthHeaderIsPrivate(t *testing.T) {
	for _, line := range []string{"X-Workspace-Auth: example", "x-team-2-auth=example"} {
		if !rules.LooksSecret(line) || base.SafeText(line, 100) == line {
			t.Fatal("custom header was not filtered")
		}
	}
}

func TestConfigNotice(t *testing.T) {
	for _, mode := range []string{"send", "expired", "denied", "superseded", "rollback"} {
		t.Run(mode, func(t *testing.T) {
			db, dir, _ := panelFixture(t)
			ctx := context.Background()
			const proposal = "Modificar uma regra privada do controlador"
			if mode == "rollback" {
				if _, err := db.Exec(`CREATE TRIGGER reject_notice BEFORE INSERT ON jobs WHEN NEW.kind='system_notice' BEGIN SELECT RAISE(ABORT,'test'); END`); err != nil {
					t.Fatal(err)
				}
			}
			_, err := panelMutate(ctx, db, dir, 1, Event{"action": "authorization_propose", "authorization_version": 0, "proposal": proposal, "ttl_minutes": 15})
			if mode == "rollback" {
				var count int
				if err == nil || db.QueryRow("SELECT count(*) FROM task_authorizations").Scan(&count) != nil || count != 0 {
					t.Fatal("proposta sem aviso")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			aid := 1
			switch mode {
			case "expired":
				_, err = db.Exec("UPDATE task_authorizations SET expires_at=1")
			case "denied":
				_, err = panelMutate(ctx, db, dir, 1, Event{"action": "authorization_deny", "authorization_id": 1, "authorization_version": 1})
			case "superseded":
				aid = 2
				_, err = panelMutate(ctx, db, dir, 1, Event{"action": "authorization_propose", "authorization_version": 1, "proposal": proposal, "ttl_minutes": 5})
			}
			if err != nil {
				t.Fatal(err)
			}
			sent := 0
			for i := 0; i < 3; i++ {
				_, err = deliverOne(ctx, db, func(_ context.Context, p slack.Post) (slack.Receipt, error) {
					sent++
					if p.Channel != botDM || p.Thread != "" || strings.Contains(base.JSON(p), proposal) || !strings.Contains(p.Text, "Válida até") || len(p.Blocks) != 3 {
						t.Fatal("aviso inesperado")
					}
					for i, action := range []string{"autorizar", "negar"} {
						want := fmt.Sprintf("%s #1 #%d", action, aid)
						line := base.Map(p.Blocks[i+1]["text"])
						if line["type"] != "plain_text" || line["text"] != want || !strings.Contains(p.Text, want) {
							t.Fatal("comando incorreto")
						}
					}
					return slack.Receipt{OK: true, TS: "1.2"}, nil
				}, time.Now)
				if err != nil {
					t.Fatal(err)
				}
			}
			want := 0
			if mode == "send" || mode == "superseded" {
				want = 1
			}
			if sent != want {
				t.Fatal("envios", sent)
			}
		})
	}
}
