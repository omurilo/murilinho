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

func TestTimeLimits(t *testing.T) {
	hour := time.Hour
	for name, c := range map[string]struct {
		running, quiet, held, heldBefore time.Duration
		investigation, stops             bool
	}{
		"long but active":           {running: 2 * hour, quiet: time.Minute},
		"waiting for a check":       {running: hour, quiet: 20 * time.Minute},
		"quiet":                     {running: hour, quiet: 31 * time.Minute, stops: true},
		"over the total":            {running: 3*hour + time.Minute, stops: true},
		"owner took long":           {running: 4 * hour, quiet: 80 * time.Minute, held: 80 * time.Minute},
		"earlier wait is not quiet": {running: 2 * hour, quiet: 31 * time.Minute, held: hour, heldBefore: hour, stops: true},
	} {
		now := time.Now()
		s := &providerStream{ctx: context.Background(), beat: now, active: now.Add(-c.quiet), activeHeld: c.heldBefore, deadline: now.Add(runLimit - c.running)}
		s.request.Held = func() time.Duration { return c.held }
		var pe *ProviderError
		err := s.check()
		if (err != nil) != c.stops || c.stops && (!errors.As(err, &pe) || pe.Reason != reasonTime) {
			t.Error(name, err)
		}
	}
	// Any event of the engine counts as activity.
	events := make(chan Event, 1)
	events <- Event{"type": "x"}
	s := &providerStream{ctx: context.Background(), events: events, beat: time.Now(), active: time.Now().Add(-29 * time.Minute), deadline: time.Now().Add(time.Hour)}
	if _, err := s.read(); err != nil || time.Since(s.active) > time.Minute {
		t.Fatal(err)
	}
}

// timeFixture runs a request until it stops by time and its notice is shown.
func timeFixture(t *testing.T) *renewCase {
	t.Helper()
	prevTeam, prevApp := slackTeam, botAppID
	slackTeam, botAppID = "TTEST", "ATEST"
	t.Cleanup(func() { slackTeam, botAppID = prevTeam, prevApp })
	db, dir, _ := panelFixture(t)
	c := &renewCase{db: db}
	c.r = Runtime{Root: dir, DB: db, History: func(context.Context, Event, string) ([]Event, error) { return nil, nil }}
	c.r.Execute = func(_ context.Context, req ProviderRequest) (string, string, map[string]int, error) {
		c.prompts = append(c.prompts, req.Prompt)
		if len(c.prompts) > 2 {
			return "s1", "pronto", nil, nil
		}
		if _, err := db.Exec(`UPDATE job_runs SET session_id='s1',tool_seen=1 WHERE finished IS NULL;
 INSERT INTO execution_steps(job_id,run_id,provider_id,tool,operation,status,may_mutate,first_seen,updated) SELECT job_id,id,'a','x','x','completed',1,1,1 FROM job_runs WHERE finished IS NULL`); err != nil {
			t.Error(err)
		}
		return "s1", "", nil, providerFailure(reasonTime)
	}
	if _, err := db.Exec("UPDATE jobs SET status='pending',motor='claude'"); err != nil {
		t.Fatal(err)
	}
	c.run(t)
	c.shown(t)
	return c
}

func (c *renewCase) shown(t *testing.T) {
	t.Helper()
	if _, err := c.db.Exec("UPDATE review_notifications SET status='done',message_ts=iif(rowid=(SELECT max(rowid) FROM review_notifications),?,'1.1')", renewTS); err != nil {
		t.Fatal(err)
	}
}

func continuePayload() Event {
	p := renewPayload(nil)
	a := base.Items(p["actions"])[0]
	a["action_id"], a["block_id"], a["action_ts"] = "run_continue", "continue_1", fmt.Sprint(panelNow())
	return p
}

func TestContinueAfterTimeLimit(t *testing.T) {
	c := timeFixture(t)
	ctx := context.Background()
	for round := 1; round <= 2; round++ {
		if s, cause := c.job(t); s != "needs_review" || cause != causeTime {
			t.Fatal(round, s, cause)
		}
		if strings.Contains(c.prompts[0], "TEMPO_ESGOTADO") || round == 2 && !strings.Contains(c.prompts[1], "TEMPO_ESGOTADO") {
			t.Fatal("the engine must know why it stopped")
		}
		if round == 2 {
			c.shown(t)
		}
		for _, k := range []string{"user", "channel", "container"} {
			bad := base.Parse(base.JSON(continuePayload()))
			base.Map(bad[k])[map[string]string{"user": "id", "channel": "id", "container": "message_ts"}[k]] = "UOUTRA0001"
			if approvalClick(ctx, c.db, bad) != nil {
				t.Fatal("accepted wrong", k)
			}
		}
		if r := approvalClick(ctx, c.db, continuePayload()); r == nil || !strings.Contains(r.Str("text"), "retomado") {
			t.Fatal(round, r)
		}
		if r := approvalClick(ctx, c.db, continuePayload()); r == nil || !strings.Contains(r.Str("text"), "já andou") {
			t.Fatal("second click", r)
		}
		c.run(t)
	}
	if s, _ := c.job(t); s != "ready" {
		t.Fatal(s)
	}
	if c.count(t, "SELECT count(*) FROM task_authorizations") != 0 {
		t.Fatal("continuing granted something")
	}
}

func TestContinueRefusals(t *testing.T) {
	for name, q := range map[string]string{
		"moved": "UPDATE jobs SET status='done',error=NULL WHERE id=1",
		"other": "UPDATE jobs SET error='transport:protocol' WHERE id=1",
		"steps": "INSERT INTO execution_steps(job_id,run_id,provider_id,tool,operation,status,may_mutate,first_seen,updated) VALUES(1,999,'b','x','x','completed',1,1,1); INSERT INTO job_runs(id,job_id,worker,started,heartbeat,finished,stage) VALUES(1000,1,0,1,1,1,'x')",
	} {
		c := timeFixture(t)
		if _, err := c.db.Exec(q); err != nil {
			t.Fatal(err)
		}
		before, _ := c.job(t)
		if r := approvalClick(context.Background(), c.db, continuePayload()); r == nil || strings.Contains(r.Str("text"), "retomado") {
			t.Error(name, r)
		}
		if after, _ := c.job(t); after != before {
			t.Error(name, before, after)
		}
	}
	c := timeFixture(t)
	if _, err := c.db.Exec("UPDATE jobs SET event=json_set(event,'$.user','UOUTRA0001') WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	if approvalClick(context.Background(), c.db, continuePayload()) != nil {
		t.Error("another person's request")
	}
}

// The panel accepts the same cause twice too: running out of time is no loop.
func TestTimeLimitIsNotARepeat(t *testing.T) {
	c := timeFixture(t)
	panelDo(t, c.db, func(tx *sql.Tx) error {
		if _, err := tx.Exec("UPDATE review_guard SET armed_cause=?", causeTime); err != nil {
			return err
		}
		return recordGuardFailure(tx, 1, 999, causeTime)
	})
	if c.count(t, "SELECT repeat_blocked FROM review_guard WHERE job_id=1") != 0 {
		t.Fatal("blocked")
	}
	shown := base.JSON(continueBlocks("x", 7))
	if !strings.Contains(shown, "continue_7") || !strings.Contains(shown, "run_continue") {
		t.Fatal(shown)
	}
}
