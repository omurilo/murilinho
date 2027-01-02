package app

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"murilinho/internal/approval"
	"murilinho/internal/base"
	"murilinho/internal/engine"
	"murilinho/internal/event"
	"murilinho/internal/gate"
	"murilinho/internal/rules"
	"murilinho/internal/slack"
	"murilinho/internal/store"
)

func TestNativeSlackButtons(t *testing.T) {
	prevTeam, prevApp := event.Team, event.AppID
	event.Team, event.AppID = "TTEST", "ATEST"
	defer func() { event.Team, event.AppID = prevTeam, prevApp }()
	for _, name := range []string{"grant", "run", "talk", "cluster", "deny", "expired", "ended", "work-grant", "work-deny"} {
		t.Run(name, func(t *testing.T) {
			mode := strings.TrimPrefix(name, "work-")
			db, _, e := panelFixture(t)
			place := event.BotDM
			if mode != name {
				place = workTest
				useWork(t, workTest)
				e["channel"], e["thread_ts"] = workTest, "8.1"
				if _, err := db.Exec("UPDATE jobs SET event=?", base.JSON(e)); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			if _, err := db.Exec("UPDATE jobs SET status='running',motor='claude'; INSERT INTO job_runs(id,job_id,worker,started,heartbeat,stage) VALUES(2,1,0,1,1,'test')"); err != nil {
				t.Fatal(err)
			}
			done := make(chan bool, 1)
			asked := Event{"cwd": "/tmp", "tool_name": "Bash", "tool_use_id": "action", "input": Event{"command": "echo private-action"}}
			if mode == "cluster" {
				panelDo(t, db, func(tx *sql.Tx) error { return gate.ReleaseTalk(tx, event.Conversation(e)) })
				asked["_held"] = []string{rules.HeldCluster}
			}
			go func() {
				done <- approval.Ask(ctx, db, 1, 2, engine.ClaudeTool, asked)
			}()
			var aid int64
			for db.QueryRow("SELECT id FROM task_authorizations WHERE provider_run_id=2").Scan(&aid) != nil {
				if ctx.Err() != nil {
					t.Fatal("no proposal")
				}
				time.Sleep(10 * time.Millisecond)
			}
			const ts = "1777000000.000001"
			var button Event
			ok, err := deliverOne(ctx, db, func(_ context.Context, p slack.Post) (slack.Receipt, error) {
				if p.Channel != place || (place != event.BotDM && p.Thread != "8.1") || len(p.Blocks) != 2 || p.Blocks[0].Str("type") != "rich_text" || len(p.Plain) != 2 || !strings.Contains(p.Text, "echo private-action") {
					t.Fatal("invalid DM")
				}
				index := 0
				switch mode {
				case "run":
					index = 1
				case "talk", "cluster":
					index = 2
				case "deny":
					index = 3
				}
				button = base.Items(p.Blocks[1]["elements"])[index]
				button["block_id"] = p.Blocks[1]["block_id"]
				button["action_ts"] = fmt.Sprint(store.Now())
				return slack.Receipt{OK: true, TS: ts}, nil
			}, time.Now)
			if err != nil || !ok {
				t.Fatal("delivery", err)
			}
			payload := Event{"type": "block_actions", "team": Event{"id": event.Team}, "api_app_id": event.AppID, "user": Event{"id": event.Owner}, "channel": Event{"id": place}, "message": Event{"ts": ts, "user": event.BotUser}, "container": Event{"type": "message", "channel_id": place, "message_ts": ts}, "actions": []Event{button}}
			for _, k := range []string{"user", "channel", "team", "message", "container", "api_app_id", "actions"} {
				altered := base.Parse(base.JSON(payload))
				delete(altered, k)
				if nativeClick(ctx, db, altered) != nil {
					t.Fatal("accepted missing", k)
				}
			}
			wrong := base.Parse(base.JSON(payload))
			base.Map(wrong["user"])["id"] = "NOTOWNER"
			if nativeClick(ctx, db, wrong) != nil {
				t.Fatal("accepted wrong user")
			}
			elsewhere := base.Parse(base.JSON(payload))
			base.Map(elsewhere["channel"])["id"], base.Map(elsewhere["container"])["channel_id"] = "C0OUTRO0001", "C0OUTRO0001"
			if nativeClick(ctx, db, elsewhere) != nil {
				t.Fatal("accepted wrong channel")
			}
			if mode == "ended" {
				_, err = db.Exec("UPDATE job_runs SET finished=1")
			}
			if mode == "expired" {
				_, err = db.Exec("UPDATE task_authorizations SET expires_at=1")
			}
			if err != nil {
				t.Fatal(err)
			}
			result := nativeClick(ctx, db, payload)
			if mode == "run" && (result.Has("text") || result.Str("ts") != ts || result.Str("channel") != place) {
				t.Fatal("run approval left a receipt in the thread")
			}
			if (result != nil) != base.In(mode, "grant", "run", "talk", "cluster", "deny") {
				t.Fatal("incorrect decision")
			}
			if nativeClick(ctx, db, payload) != nil {
				t.Fatal("duplicate")
			}
			if mode == "ended" {
				cancel()
			}
			if <-done != base.In(mode, "grant", "run", "talk", "cluster") {
				t.Fatal("incorrect provider response")
			}
			if (gate.TalkUntil(db, event.Conversation(e)) > 0) != base.In(mode, "talk", "cluster") || gate.ClusterReleased(db, event.Conversation(e)) != (mode == "cluster") {
				t.Fatal("conversation grant")
			}
			next := Event{"cwd": "/tmp", "input": Event{"command": "touch x"}}
			if approval.RunCovers(db, 2, engine.ClaudeTool, next) != (mode == "run") || approval.RunCovers(db, 3, engine.ClaudeTool, next) || approval.RunCovers(db, 2, engine.ClaudeTool, Event{"cwd": "/tmp", "input": Event{"command": "cat .env"}}) {
				t.Fatal("run grant scope")
			}
			if _, err = db.Exec("UPDATE job_runs SET finished=1"); err != nil || approval.RunCovers(db, 2, engine.ClaudeTool, next) {
				t.Fatal("run grant outlived its execution")
			}
		})
	}
}

// What the owner cannot read in full is never offered for a decision.
func TestActionNotShown(t *testing.T) {
	for name, in := range map[string]Event{
		"AskUserQuestion": {"command": "pwd"},
		"Bash":            {"command": strings.Repeat("echo a;", 9000)},
		"Read":            {},
	} {
		if label, raw := approval.Details(engine.ClaudeTool, Event{"tool_name": name, "tool_use_id": "t", "cwd": "/tmp", "input": in}); label != "" || raw != "" {
			t.Error(name, label)
		}
	}
	if label, _ := approval.Details(engine.ClaudeTool, Event{"tool_name": "Write", "tool_use_id": "t", "cwd": "/tmp", "input": Event{"file_path": "/x", "content": strings.Repeat("linha\n", 9000)}}); label == "" {
		t.Error("a long file is shown in part")
	}
}
