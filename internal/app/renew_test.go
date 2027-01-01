package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"murilinho/internal/base"
)

type renewCase struct {
	r       Runtime
	db      *sql.DB
	prompts []string
	updates []Event
	fail    error
	message bool
}

const renewTS = "1777000000.000001"

func (c *renewCase) api(_ context.Context, identity, method string, p map[string]any) (Event, error) {
	if identity == "bot_token" && method == "chat.update" {
		c.updates = append(c.updates, Event(p))
	}
	if method == "users.info" {
		return Event{"ok": true}, nil
	}
	return Event{"ok": true}, c.fail
}

// renewFixture runs a real request until its approval runs out of time.
func renewFixture(t *testing.T, delivered bool) *renewCase {
	t.Helper()
	prevTeam, prevApp := slackTeam, botAppID
	slackTeam, botAppID = "TTEST", "ATEST"
	t.Cleanup(func() { slackTeam, botAppID = prevTeam, prevApp })
	db, dir, _ := panelFixture(t)
	c := &renewCase{db: db}
	c.r = Runtime{Root: dir, DB: db, History: func(context.Context, Event, string) ([]Event, error) { return nil, nil }}
	c.r.Execute = func(_ context.Context, req ProviderRequest) (string, string, map[string]int, error) {
		c.prompts = append(c.prompts, req.Prompt)
		if len(c.prompts) > 1 {
			return "s1", "pronto", nil, nil
		}
		_ = req.Observe(Event{"type": "murilinho.process", "pid": 1})
		if _, err := db.Exec(`UPDATE job_runs SET session_id='s1',tool_seen=1 WHERE finished IS NULL;
 INSERT INTO execution_steps(job_id,run_id,provider_id,tool,operation,status,may_mutate,first_seen,updated) SELECT job_id,id,'a','x','x','completed',1,1,1 FROM job_runs WHERE finished IS NULL`); err != nil {
			t.Error(err)
		}
		go c.expire(t, delivered)
		if req.Approve(claudeTool, Event{"cwd": "/tmp", "tool_name": "Bash", "tool_use_id": "a", "input": Event{"command": "touch um-arquivo"}}) || req.Denied() != lapsedReply {
			t.Error("approval should have run out of time")
		}
		return "s1", "", nil, providerFailure("approval_required")
	}
	if _, err := db.Exec("UPDATE jobs SET status='pending',motor='claude'"); err != nil {
		t.Fatal(err)
	}
	c.run(t)
	return c
}
func (c *renewCase) expire(t *testing.T, delivered bool) {
	for range 300 {
		var aid int64
		if c.db.QueryRow("SELECT id FROM task_authorizations WHERE status='pending'").Scan(&aid) == nil {
			_, err := deliverOne(context.Background(), c.db, func(_ context.Context, p SlackPost) (Receipt, error) {
				return Receipt{OK: delivered, TS: renewTS}, nil
			}, time.Now)
			if err == nil {
				_, err = c.db.Exec("UPDATE task_authorizations SET expires_at=?", panelNow()-1)
			}
			if err != nil {
				t.Error(err)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Error("no proposal")
}
func (c *renewCase) run(t *testing.T) {
	t.Helper()
	var j *Job
	panelDo(t, c.db, func(tx *sql.Tx) (err error) { j, err = claim(tx, unixNow()+10); return err })
	if j == nil {
		t.Fatal("nothing to run")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := c.r.perform(ctx, *j); err != nil && !errors.As(err, new(*ProviderError)) {
		t.Fatal(err)
	}
}
func (c *renewCase) job(t *testing.T) (status, cause string) {
	t.Helper()
	if err := c.db.QueryRow("SELECT status,coalesce(error,'') FROM jobs WHERE id=1").Scan(&status, &cause); err != nil {
		t.Fatal(err)
	}
	return
}
func (c *renewCase) count(t *testing.T, q string) (n int) {
	t.Helper()
	if err := c.db.QueryRow(q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return
}
func renewPayload(update Event) Event {
	button := Event{"type": "button", "action_id": "approval_renew", "value": "1", "block_id": "approval_1", "action_ts": fmt.Sprint(panelNow())}
	return Event{"type": "block_actions", "team": Event{"id": slackTeam}, "api_app_id": botAppID, "user": Event{"id": owner}, "channel": Event{"id": botDM}, "message": Event{"ts": renewTS, "user": botUser}, "container": Event{"type": "message", "channel_id": botDM, "message_ts": renewTS}, "actions": []Event{button}}
}

func TestRenewExpiredApproval(t *testing.T) {
	c := renewFixture(t, true)
	ctx := context.Background()
	if s, cause := c.job(t); s != "needs_review" || cause != causeLapsed {
		t.Fatal(s, cause)
	}
	if c.count(t, "SELECT count(*) FROM review_notifications") != 0 {
		t.Fatal("two alerts for the same thing")
	}
	for range 2 {
		if err := c.r.lapse(ctx, c.api); err != nil {
			t.Fatal(err)
		}
	}
	if len(c.updates) != 1 {
		t.Fatal("the message must change exactly once", len(c.updates))
	}
	shown := base.JSON(c.updates[0])
	if u := c.updates[0]; u.Str("ts") != renewTS || u.Str("channel") != botDM || !strings.Contains(shown, "venceu sem resposta") || !strings.Contains(shown, "Renovar pedido") || !strings.Contains(shown, "Pedido #1") {
		t.Fatal(shown)
	}
	for _, gone := range []string{"approval_grant", "approval_run", "approval_deny", "touch um-arquivo", "Expira em"} {
		if strings.Contains(shown, gone) {
			t.Error("still shown:", gone)
		}
	}
	for _, k := range []string{"user", "channel", "container"} {
		bad := base.Parse(base.JSON(renewPayload(nil)))
		base.Map(bad[k])[map[string]string{"user": "id", "channel": "id", "container": "message_ts"}[k]] = "UOUTRA0001"
		if approvalClick(ctx, c.db, bad) != nil {
			t.Fatal("accepted wrong", k)
		}
	}
	if s, _ := c.job(t); s != "needs_review" {
		t.Fatal("resumed by a refused click")
	}
	if r := approvalClick(ctx, c.db, renewPayload(nil)); r == nil || !strings.Contains(r.Str("text"), "Pedido renovado") {
		t.Fatal(r)
	}
	if s, cause := c.job(t); s != "pending" || cause != "review_resume" {
		t.Fatal(s, cause)
	}
	// A renewal is never a permission.
	if c.count(t, "SELECT count(*) FROM task_authorizations WHERE status IN ('granted','consumed')") != 0 {
		t.Fatal("renewal granted something")
	}
	if r := approvalClick(ctx, c.db, renewPayload(nil)); r == nil || !strings.Contains(r.Str("text"), "Não dá para renovar") {
		t.Fatal("second click", r)
	}
	c.run(t)
	if len(c.prompts) != 2 || strings.Contains(c.prompts[0], "APROVACAO_VENCIDA") || !strings.Contains(c.prompts[1], "APROVACAO_VENCIDA") {
		t.Fatal("the engine was not told that nobody refused")
	}
	if s, _ := c.job(t); s != "ready" {
		t.Fatal(s)
	}
}

func TestRenewRefusals(t *testing.T) {
	for name, change := range map[string]string{
		"moved":  "UPDATE jobs SET status='done',error=NULL WHERE id=1",
		"other":  "UPDATE jobs SET error='transport:protocol' WHERE id=1",
		"guest":  "UPDATE jobs SET event=json_set(event,'$.user','UOUTRA0001') WHERE id=1",
		"steps":  "INSERT INTO execution_steps(job_id,run_id,provider_id,tool,operation,status,may_mutate,first_seen,updated) VALUES(1,999,'b','x','x','completed',1,1,1)",
		"repeat": "UPDATE review_guard SET repeat_blocked=1",
	} {
		t.Run(name, func(t *testing.T) {
			c := renewFixture(t, true)
			if _, err := c.db.Exec(change); err != nil {
				t.Fatal(err)
			}
			before, _ := c.job(t)
			if err := c.r.lapse(context.Background(), c.api); err != nil || len(c.updates) != 1 {
				t.Fatal(err, len(c.updates))
			}
			if shown := base.JSON(c.updates[0]); strings.Contains(shown, "approval_") || !strings.Contains(shown, "não vale mais") {
				t.Fatal(shown)
			}
			if r := approvalClick(context.Background(), c.db, renewPayload(nil)); !strings.Contains(r.Str("text"), "Não dá para renovar") {
				t.Fatal(r)
			}
			if after, _ := c.job(t); after != before {
				t.Fatal(before, after)
			}
		})
	}
}

// Running out of time again must not lock the request.
func TestRenewTwice(t *testing.T) {
	c := renewFixture(t, true)
	panelDo(t, c.db, func(tx *sql.Tx) error {
		if err := panelExec(tx, "UPDATE review_guard SET armed_cause=?", causeLapsed); err != nil {
			return err
		}
		return recordGuardFailure(tx, 1, 77, causeLapsed)
	})
	if c.count(t, "SELECT repeat_blocked FROM review_guard WHERE job_id=1") != 0 {
		t.Fatal("blocked as a repeated failure")
	}
}

func TestLapseFallback(t *testing.T) {
	// The approval never reached Slack: the usual review notice goes out.
	if c := renewFixture(t, false); c.count(t, "SELECT count(*) FROM review_notifications") != 1 {
		t.Fatal("owner was not told")
	}
	// Slack keeps refusing the change: retry a few times, then the same notice.
	c := renewFixture(t, true)
	c.fail = errors.New("slack:unavailable")
	for range lapseTries + 2 {
		if err := c.r.lapse(context.Background(), c.api); err != nil {
			t.Fatal(err)
		}
		if _, err := c.db.Exec("UPDATE jobs SET event=json_remove(event,'$._lapse_after') WHERE kind='system_notice'"); err != nil {
			t.Fatal(err)
		}
	}
	if len(c.updates) != lapseTries || c.count(t, "SELECT count(*) FROM review_notifications") != 1 {
		t.Fatal(len(c.updates))
	}
}

// An expired message approval stops the run, so the request can be renewed.
func TestMessageApprovalLapse(t *testing.T) {
	for _, lapsed := range []bool{true, false} {
		m, calls, _ := messageFixture(t, modeRisk)
		stopped := false
		m.stop = func() { stopped = true }
		m.approve = func(Event) bool {
			if lapsed {
				if _, err := m.db.Exec("INSERT INTO task_authorizations(job_id,proposal,scope,status,created,expires_at,actor,source,provider_run_id) VALUES(1,'{}',?,'expired',1,2,'x','provider',5)", nativeScope); err != nil {
					t.Fatal(err)
				}
			}
			return false
		}
		_, err := m.handle(context.Background(), 1, Event{"tool": messageSend, "input": Event{"destino": "CGERAL0001", "texto": "oi"}})
		if err == nil || stopped != lapsed || strings.Contains(err.Error(), "venceu") != lapsed || len(posts(*calls)) != 0 {
			t.Fatal(lapsed, stopped, err)
		}
	}
	if messageWait <= approvalMax*time.Minute {
		t.Fatal("the tool gives up before the approval")
	}
}

func TestClaudeLapsedReply(t *testing.T) {
	for _, lapsed := range []bool{true, false} {
		var sent Event
		s := &providerStream{ctx: context.Background(), request: ProviderRequest{Root: "/tmp", Approve: func(string, Event) bool { return false }, Denied: func() string { return map[bool]string{true: lapsedReply}[lapsed] }}, write: func(e Event) error { sent = e; return nil }}
		err := s.claudeApproval(Event{"request_id": "r", "request": Event{"subtype": claudeTool, "tool_name": "Bash", "tool_use_id": "a", "input": Event{"command": "touch x"}}})
		if err == nil || strings.Contains(base.JSON(sent), "não negou") != lapsed {
			t.Fatal(lapsed, err, base.JSON(sent))
		}
	}
}
