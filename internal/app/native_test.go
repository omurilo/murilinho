package app

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"murilinho/internal/base"
)

func TestClaudeNativeFlow(t *testing.T) {
	for _, mode := range []string{"allow", "deny", "readonly", "sensitive", "unknown", "panic", "malformed"} {
		t.Run(mode, func(t *testing.T) {
			p := fakeProvider(t, "claude")
			p.request.ReadOnly = mode == "readonly"
			input := Event{"command": "pwd"}
			req := Event{"subtype": "can_use_tool", "tool_use_id": "tool", "tool_name": "Bash", "input": input}
			switch mode {
			case "unknown":
				req["tool_name"] = "AskUserQuestion"
			case "sensitive":
				input["command"] = "cat .env"
			case "malformed":
				delete(req, "tool_use_id")
			}
			calls := 0
			p.request.Approve = func(m string, v Event) bool {
				calls++
				if mode == "panic" {
					panic("test")
				}
				if m != claudeTool || !reflect.DeepEqual(v["input"], input) {
					t.Fatal("different input")
				}
				return mode == "allow"
			}
			p.incoming <- Event{"type": "control_request", "request_id": "r1", "request": req}
			p.incoming <- Event{"type": "result", "session_id": "active-session", "subtype": "success", "result": "continued"}
			err := p.execute()
			if len(p.sent) != 2 || p.sent[1]["type"] != "control_response" {
				t.Fatal("incorrect request count")
			}
			reply := base.Map(p.sent[1]["response"])
			if reply["request_id"] != "r1" {
				t.Fatal("correlation")
			}
			res := base.Map(reply["response"])
			if mode == "allow" {
				if err != nil || p.answer != "continued" || !reflect.DeepEqual(res, Event{"behavior": "allow", "updatedInput": input}) {
					t.Fatal("failed continuation", err)
				}
			} else if (err == nil) != (mode == "unknown" || mode == "malformed") || res["behavior"] != "deny" {
				t.Fatal("expected denial")
			}
			if (calls == 1) != panelIn(mode, "allow", "deny", "panic", "sensitive") {
				t.Fatal("unexpected approval")
			}
		})
	}
}

func TestCodexFilePrompt(t *testing.T) {
	p := fakeProvider(t, "codex")
	p.request.Approve = func(method string, r Event) bool {
		return method == codexFile && len(base.Items(r["changes"])) == 1
	}
	p.hook = func(ev Event) {
		if ev["method"] == "turn/start" {
			p.notify("item/started", Event{"turnId": "sol", "threadId": "existing", "item": Event{"id": "change", "type": "fileChange", "changes": []any{Event{"path": "example.txt", "diff": "+sample"}}}})
			p.incoming <- Event{"id": 81, "method": codexFile, "params": Event{"threadId": "existing", "turnId": "sol", "itemId": "change"}}
		}
		if ev["id"] == 81 {
			if !reflect.DeepEqual(ev["result"], Event{"decision": "accept"}) {
				t.Fatal("wrong decision")
			}
			p.finish("sol")
		}
	}
	if err := p.execute(); err != nil || p.answer != "answer sol" {
		t.Fatal(err)
	}
	c := codexTransport{providerStream: p.providerStream, turn: "sol"}
	for _, params := range []Event{{"turnId": "wrong"}, {"threadId": "wrong"}, {"availableDecisions": []any{"acceptForSession", "decline"}}} {
		if c.matchesApproval(codexCommand, params) {
			t.Fatal("scope mismatch")
		}
	}
	if c.matchesApproval(codexFile, Event{"grantRoot": "/tmp"}) {
		t.Fatal("unexpected directory permission")
	}
}

func TestNativeSlackButtons(t *testing.T) {
	prevTeam, prevApp := slackTeam, botAppID
	slackTeam, botAppID = "TTEST", "ATEST"
	defer func() { slackTeam, botAppID = prevTeam, prevApp }()
	for _, name := range []string{"grant", "run", "talk", "cluster", "deny", "expired", "ended", "work-grant", "work-deny"} {
		t.Run(name, func(t *testing.T) {
			mode := strings.TrimPrefix(name, "work-")
			db, _, e := panelFixture(t)
			place := botDM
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
				panelDo(t, db, func(tx *sql.Tx) error { return releaseTalk(tx, eventConversation(e)) })
				asked["_held"] = []string{heldCluster}
			}
			go func() {
				done <- nativeApproval(ctx, db, 1, 2, claudeTool, asked)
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
			ok, err := deliverOne(ctx, db, func(_ context.Context, p SlackPost) (Receipt, error) {
				if p.Channel != place || (place != botDM && p.Thread != "8.1") || len(p.Blocks) != 2 || p.Blocks[0].Str("type") != "rich_text" || len(p.Plain) != 2 || !strings.Contains(p.Text, "echo private-action") {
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
				button["action_ts"] = fmt.Sprint(panelNow())
				return Receipt{OK: true, TS: ts}, nil
			}, time.Now)
			if err != nil || !ok {
				t.Fatal("delivery", err)
			}
			payload := Event{"type": "block_actions", "team": Event{"id": slackTeam}, "api_app_id": botAppID, "user": Event{"id": owner}, "channel": Event{"id": place}, "message": Event{"ts": ts, "user": botUser}, "container": Event{"type": "message", "channel_id": place, "message_ts": ts}, "actions": []Event{button}}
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
			if (result != nil) != panelIn(mode, "grant", "run", "talk", "cluster", "deny") {
				t.Fatal("incorrect decision")
			}
			if nativeClick(ctx, db, payload) != nil {
				t.Fatal("duplicate")
			}
			if mode == "ended" {
				cancel()
			}
			if <-done != panelIn(mode, "grant", "run", "talk", "cluster") {
				t.Fatal("incorrect provider response")
			}
			if (talkUntil(db, eventConversation(e)) > 0) != panelIn(mode, "talk", "cluster") || clusterReleased(db, eventConversation(e)) != (mode == "cluster") {
				t.Fatal("conversation grant")
			}
			next := Event{"cwd": "/tmp", "input": Event{"command": "touch x"}}
			if runApproved(db, 2, claudeTool, next) != (mode == "run") || runApproved(db, 3, claudeTool, next) || runApproved(db, 2, claudeTool, Event{"cwd": "/tmp", "input": Event{"command": "cat .env"}}) {
				t.Fatal("run grant scope")
			}
			if _, err = db.Exec("UPDATE job_runs SET finished=1"); err != nil || runApproved(db, 2, claudeTool, next) {
				t.Fatal("run grant outlived its execution")
			}
		})
	}
}
