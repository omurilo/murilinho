package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"murilinho/internal/base"
	"murilinho/internal/engine"
	"murilinho/internal/event"
	"murilinho/internal/slack"
	"murilinho/internal/store"
)

// A block is the answer of the owner: the request ends, says so and keeps the
// session, so the conversation goes on from there.
func TestBlockedActionAnswers(t *testing.T) {
	for _, c := range []struct{ state, status, cause string }{{"denied", "ready", ""}, {"consumed", "needs_review", causeRefused}} {
		db, dir, _ := panelFixture(t)
		r := Runtime{Root: dir, DB: db, History: func(context.Context, Event, string) ([]Event, error) { return nil, nil }}
		r.Execute = func(context.Context, engine.Request) (string, string, map[string]int, error) {
			if _, err := db.Exec(`INSERT INTO task_authorizations(job_id,proposal,scope,status,created,expires_at,actor,source,provider_run_id)
 SELECT job_id,'{}','provider_command',?,1,?,?,'slack',id FROM job_runs WHERE finished IS NULL`, c.state, store.Now()+99, event.Owner); err != nil {
				t.Error(err)
			}
			return "s1", "", nil, engine.Failure("approval_required")
		}
		if _, err := db.Exec("UPDATE jobs SET status='pending',motor='claude'"); err != nil {
			t.Fatal(err)
		}
		k := &renewCase{db: db, r: r}
		k.run(t)
		if s, cause := k.job(t); s != c.status || cause != c.cause {
			t.Fatal(c.state, s, cause)
		}
		if c.state != "denied" {
			continue
		}
		if k.count(t, "SELECT count(*) FROM review_notifications") != 0 || k.count(t, "SELECT count(*) FROM sessions WHERE session_id='s1'") != 1 {
			t.Error("treated as a failure")
		}
		if _, err := deliverOne(context.Background(), db, func(_ context.Context, p slack.Post) (slack.Receipt, error) {
			if !strings.Contains(p.Text, "não foi executada") {
				t.Error(p.Text)
			}
			return slack.Receipt{OK: true, TS: "1.1"}, nil
		}, time.Now); err != nil {
			t.Fatal(err)
		}
	}
}

// Silence is accepted only among other people and when the engine says so.
func TestSilentMention(t *testing.T) {
	const closed = "<murilinho_context_v1>{\"outcome\":\"completed\",\"summary\":\"não havia pedido\"}</murilinho_context_v1>"
	for name, c := range map[string]struct{ channel, answer, status string }{
		"mention":     {"CTIME00001", closed, "done"},
		"no word":     {"CTIME00001", "", "needs_review"},
		"not done":    {"CTIME00001", strings.Replace(closed, "completed", "blocked", 1), "needs_review"},
		"to the bot":  {event.BotDM, closed, "needs_review"},
		"direct":      {"DOUTRA0001", closed, "needs_review"},
		"with answer": {"CTIME00001", "oi " + closed, "ready"},
	} {
		db, dir, e := panelFixture(t)
		e["channel"], e["text"] = c.channel, "<@UOUTRA0001> o <@"+event.BotUser+"> vai mexer nisso"
		if _, err := db.Exec("UPDATE jobs SET status='pending',motor='claude',event=?,conversation=?", base.JSON(e), event.Conversation(e)); err != nil {
			t.Fatal(err)
		}
		k := &renewCase{db: db}
		k.r = Runtime{Root: dir, DB: db, History: func(context.Context, Event, string) ([]Event, error) { return nil, nil }}
		k.r.Execute = func(_ context.Context, req engine.Request) (string, string, map[string]int, error) {
			if strings.Contains(req.Prompt, "MENÇÃO SEM PEDIDO") != (c.channel == "CTIME00001") {
				t.Error(name, "prompt")
			}
			return "s1", c.answer, nil, nil
		}
		k.run(t)
		if s, cause := k.job(t); s != c.status {
			t.Error(name, s, cause)
		}
	}
}
