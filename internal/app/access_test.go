package app

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"murilinho/internal/base"
	"murilinho/internal/engine"
	"murilinho/internal/event"
	"murilinho/internal/gate"
	"murilinho/internal/slack"
	"murilinho/internal/store"
)

const reader, stranger = "UREADER", "USTRANGER"

func accessSend(t *testing.T, db *sql.DB, e Event) string {
	t.Helper()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	out, err := command(tx, 1, e)
	if err != nil || tx.Commit() != nil {
		t.Fatal(err)
	}
	return out
}
func ownerSays(text string) Event {
	return Event{"kind": "request", "user": event.Owner, "channel": event.BotDM, "ts": "5", "text": text}
}

func TestAccessCommand(t *testing.T) {
	db, _, _ := panelFixture(t)
	guest := func(user, text string) Event {
		return Event{"kind": "bot_mention", "user": user, "channel": "C0OUTRO0001", "ts": "6", "text": "<@UBOT> " + text}
	}
	if !strings.Contains(accessSend(t, db, ownerSays("acesso status")), "Nenhum acesso") {
		t.Fatal("default must be owner only")
	}
	// Only the owner, in the owner's home, in a clean message.
	elsewhere := ownerSays("acesso dar <@ureader> leitura")
	elsewhere["channel"] = "C0OUTRO0001"
	edited := ownerSays("acesso dar <@ureader> leitura")
	edited["edited"] = Event{"ts": "7"}
	other := ownerSays("acesso dar <@ureader> leitura")
	other["user"] = stranger
	self := guest(reader, "acesso dar <@ureader> leitura")
	for _, e := range []Event{elsewhere, edited, other, self, ownerSays("acesso dar <@uowner> leitura"), ownerSays("acesso dar <@ureader> admin")} {
		accessSend(t, db, e)
		if holds(db, reader, capRead) || holds(db, event.Owner, capRead) {
			t.Fatal("granted", e)
		}
	}
	if out := accessSend(t, db, ownerSays("acesso dar <@ureader|ana> leitura 2h")); !strings.Contains(out, "<@"+reader+">") || !holds(db, reader, capRead) || holds(db, stranger, capRead) || holds(db, reader, "fila") {
		t.Fatal("grant", out)
	}
	if !delegated(db, guest(reader, "olha os pods")) || delegated(db, guest(stranger, "olha os pods")) || delegated(db, Event{"kind": "incoming", "user": reader}) || delegated(db, Event{"kind": "bot_mention", "user": reader, "bot_id": "B1"}) {
		t.Fatal("delegation scope")
	}
	// A delegated local command runs only for its holder.
	if accessSend(t, db, guest(reader, "fila status")) != "" {
		t.Fatal("read access must not unlock commands")
	}
	accessSend(t, db, ownerSays("acesso dar <@ureader> fila"))
	if accessSend(t, db, guest(reader, "fila status")) == "" || accessSend(t, db, guest(stranger, "fila status")) != "" || accessSend(t, db, guest(reader, "paralelo 2")) != "" || accessSend(t, db, guest(reader, "permissão admin")) != "" || accessSend(t, db, guest(reader, "acesso status")) != "" {
		t.Fatal("delegated command scope")
	}
	if gate.Mode(db) != engine.ModeRisk {
		t.Fatal("mode changed by a guest")
	}
	if out := accessSend(t, db, ownerSays("acesso status")); !strings.Contains(out, "leitura") || !strings.Contains(out, "fila") {
		t.Fatal("status", out)
	}
	// Expiry and revocation take effect at once.
	if _, err := db.Exec("UPDATE access_grants SET expires_at=1 WHERE capability=?", capRead); err != nil || holds(db, reader, capRead) {
		t.Fatal("expired access still valid", err)
	}
	accessSend(t, db, ownerSays("acesso tirar <@ureader> tudo"))
	if holds(db, reader, "fila") || accessSend(t, db, guest(reader, "fila status")) != "" {
		t.Fatal("revoked access still valid")
	}
	var n int
	if db.QueryRow("SELECT count(*) FROM access_audit WHERE action IN ('grant','use','revoke')").Scan(&n) != nil || n != 5 {
		t.Fatal("audit", n)
	}
}

func TestReaderMayApprove(t *testing.T) {
	bash := func(cmd string) Event { return Event{"tool_name": "Bash", "input": Event{"command": cmd}} }
	for cmd, want := range map[string]bool{
		"kubectl --context prod get pods -n pay":      true,
		"kubectl logs deploy/api -n pay --tail=50":    true,
		"aws ec2 describe-instances":                  true,
		"kubectl get secret api -o yaml":              false,
		"kubectl delete pod api-1":                    false,
		"kubectl get pods | xargs kubectl delete pod": false,
		"kubectl get pods > /tmp/x":                   false,
		"kubectl exec -it api-1 -- sh":                false,
		"kubectl port-forward svc/api 8080":           false,
		"echo $(kubectl delete pod x)":                false,
		"cat .env":                                    false,
		"curl https://example.com":                    false,
		"git push":                                    false,
		"":                                            false,
	} {
		if readerMayApprove(engine.ClaudeTool, bash(cmd)) != want || readerMayApprove(engine.CodexCommand, Event{"command": cmd}) != want {
			t.Fatal(cmd)
		}
	}
	if readerMayApprove(engine.ClaudeTool, Event{"tool_name": "Write", "input": Event{"file_path": "x"}}) || readerMayApprove(engine.ClaudeTool, Event{"tool_name": "mcp__slack__read_channel", "input": Event{}}) || readerMayApprove(engine.CodexFile, Event{}) || readerMayApprove(engine.CodexCommand, Event{"command": "ls", "additionalPermissions": Event{}}) || readerMayApprove(engine.ClaudeTool, Event{"tool_name": "Bash", "input": Event{"command": "ls", "dangerouslyDisableSandbox": true}}) {
		t.Fatal("only plain shell consults are the reader's to approve")
	}
}

func TestReaderApproval(t *testing.T) {
	prevTeam, prevApp := event.Team, event.AppID
	event.Team, event.AppID = "TTEST", "ATEST"
	defer func() { event.Team, event.AppID = prevTeam, prevApp }()
	const room, ts = "C0OUTRO0001", "1777000000.000001"
	for _, name := range []string{"consult", "change", "stranger", "revoked", "no-access"} {
		t.Run(name, func(t *testing.T) {
			db, _, _ := panelFixture(t)
			e := Event{"kind": "bot_mention", "user": reader, "channel": room, "thread_ts": "8.1", "ts": "9", "text": "<@UBOT> olha os pods"}
			if _, err := db.Exec("UPDATE jobs SET status='running',motor='claude',kind='bot_mention',event=?; INSERT INTO job_runs(id,job_id,worker,started,heartbeat,stage) VALUES(2,1,0,1,1,'test')", base.JSON(e)); err != nil {
				t.Fatal(err)
			}
			if name != "no-access" {
				accessSend(t, db, ownerSays("acesso dar <@ureader> leitura"))
			}
			cmd := "kubectl get pods -n pay"
			if name == "change" {
				cmd = "kubectl delete pod api-1"
			}
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			done := make(chan bool, 1)
			go func() {
				done <- nativeApproval(ctx, db, 1, 2, engine.ClaudeTool, Event{"cwd": "/tmp", "tool_name": "Bash", "tool_use_id": "action", "input": Event{"command": cmd}})
			}()
			if name == "no-access" {
				if <-done {
					t.Fatal("a guest without access proposed an action")
				}
				return
			}
			var aid int64
			for db.QueryRow("SELECT id FROM task_authorizations WHERE provider_run_id=2").Scan(&aid) != nil {
				if ctx.Err() != nil {
					t.Fatal("no proposal")
				}
				time.Sleep(10 * time.Millisecond)
			}
			place, buttons := room, 2
			if name == "change" {
				place, buttons = event.BotDM, 3
			}
			var grant Event
			ok, err := deliverOne(ctx, db, func(_ context.Context, p slack.Post) (slack.Receipt, error) {
				if p.Channel != place || (place == room && p.Thread != "8.1") || len(p.Blocks) != 2 || len(base.Items(p.Blocks[1]["elements"])) != buttons || !strings.Contains(p.Text, cmd) || !strings.Contains(p.Text, "<@"+reader+">") {
					t.Fatal("wrong approval notice", p.Channel, p.Thread, p.Text)
				}
				grant = base.Items(p.Blocks[1]["elements"])[0]
				grant["block_id"] = p.Blocks[1]["block_id"]
				grant["action_ts"] = fmt.Sprint(store.Now())
				return slack.Receipt{OK: true, TS: ts}, nil
			}, time.Now)
			if err != nil || !ok {
				t.Fatal("delivery", err)
			}
			click := func(user string, button Event) Event {
				return nativeClick(ctx, db, Event{"type": "block_actions", "team": Event{"id": event.Team}, "api_app_id": event.AppID, "user": Event{"id": user}, "channel": Event{"id": place}, "message": Event{"ts": ts, "user": event.BotUser}, "container": Event{"type": "message", "channel_id": place, "message_ts": ts}, "actions": []Event{button}})
			}
			whole := base.Parse(base.JSON(grant))
			whole["action_id"] = "approval_run"
			if click(stranger, grant) != nil || click(reader, whole) != nil {
				t.Fatal("accepted a click outside the delegation")
			}
			actor := reader
			switch name {
			case "change":
				// Not a consult: only the owner decides, in the owner's home.
				if click(reader, grant) != nil {
					t.Fatal("reader approved a change")
				}
				actor = event.Owner
			case "stranger":
				cancel()
				if <-done {
					t.Fatal("approved without a decision")
				}
				return
			case "revoked":
				accessSend(t, db, ownerSays("acesso tirar <@ureader> leitura"))
				if click(reader, grant) != nil {
					t.Fatal("approved after losing access")
				}
				cancel()
				if <-done {
					t.Fatal("approved without a decision")
				}
				return
			}
			if click(actor, grant) == nil || !<-done {
				t.Fatal("valid decision refused")
			}
			var by string
			if db.QueryRow("SELECT actor FROM authorization_audit WHERE authorization_id=? AND action='grant'", aid).Scan(&by) != nil || by != actor {
				t.Fatal("audit actor", by)
			}
		})
	}
}
