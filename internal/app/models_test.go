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
	"murilinho/internal/engine"
	"murilinho/internal/event"
	"murilinho/internal/models"
	"murilinho/internal/slack"
	"murilinho/internal/store"
)

var sampleCodex = []engine.Model{{ID: "gpt-9.2-astra", Name: "GPT-9.2-Astra", Detail: "Capaz"}, {ID: "gpt-9.1-astra", Name: "GPT-9.1-Astra"}, {ID: "gpt-9.1-sol", Name: "GPT-9.1-Sol", Detail: "Rápido"}, {ID: "gpt-9-sol", Name: "GPT-9-Sol"}, {ID: "gpt-9-luna", Name: "GPT-9-Luna"}}
var sampleClaude = []engine.Model{{ID: "opus", Name: "Opus 9.5"}, {ID: "claude-opus-9-6", Name: "Opus 9.6"}, {ID: "sonnet[1m]", Name: "Sonnet 9 (1M)"}, {ID: "haiku", Name: "Haiku 9"}}

func TestFindModel(t *testing.T) {
	for _, c := range []struct {
		list       []engine.Model
		name, want string
	}{
		{sampleCodex, "astra", "gpt-9.2-astra"}, {sampleCodex, "sol", "gpt-9.1-sol"}, {sampleCodex, "gpt-9-sol", "gpt-9-sol"}, {sampleCodex, "9.1-astra", "gpt-9.1-astra"}, {sampleCodex, "GPT-9-Luna", "gpt-9-luna"},
		{sampleClaude, "opus", "opus"}, {sampleClaude, "opus-9.6", "claude-opus-9-6"}, {sampleClaude, "sonnet[1m]", "sonnet[1m]"}, {sampleClaude, "claude-opus-9-6", "claude-opus-9-6"},
		{sampleCodex, "opus", ""}, {sampleCodex, "so", ""}, {sampleCodex, "", ""}, {nil, "sol", ""}, {sampleClaude, "opu", ""},
	} {
		if m, _ := engine.FindModel(c.list, c.name); m.ID != c.want {
			t.Error(c.name, m.ID, c.want)
		}
	}
}

func TestModelCommandShape(t *testing.T) {
	for text, want := range map[string]string{
		"modelos": "|", "modelo": "|", "modelo status": "status|", "modelo padrão": "padrão|", "modelo gpt-9.1-sol sempre": "gpt-9.1-sol|sempre", "modelo sonnet[1m] aqui": "sonnet[1m]|aqui",
		"usa o opus pra essa tarefa": "opus|", "por favor usa o astra": "astra|", "modelo sol para este assunto": "sol|",
	} {
		key, m := matchCommand(text)
		if key != "model" || m[2]+m[4]+"|"+m[3] != want {
			t.Error(text, key, m)
		}
	}
	for _, text := range []string{"usa o git pra isso", "modelo de dados do serviço novo", "modelos de deploy", "qual modelo", "use sonnet e depois faz o deploy"} {
		if key, _ := matchCommand(text); key == "model" {
			t.Error("plain text taken as a command:", text)
		}
	}
}

func TestRunModel(t *testing.T) {
	db := fixture(t)
	if models.Run(db, "codex", "") != engine.CodexFallback || models.Run(db, "claude", "") != "" {
		t.Fatal("before the first list")
	}
	panelDo(t, db, func(tx *sql.Tx) error {
		return errors.Join(models.Save(tx, "codex", sampleCodex), models.Save(tx, "claude", sampleClaude))
	})
	for _, c := range [][3]string{{"codex", "", "gpt-9.1-sol"}, {"codex", "gpt-9-luna", "gpt-9-luna"}, {"codex", "opus", "gpt-9.1-sol"}, {"codex", "claude-opus-9-6", "gpt-9.1-sol"}, {"claude", "gpt-6.2-sol", ""}, {"claude", "haiku", "haiku"}, {"claude", "", ""}} {
		if got := models.Run(db, c[0], c[1]); got != c[2] {
			t.Error(c, got)
		}
	}
}

// From the list to the button to the next request, for both engines.
func TestModelSelection(t *testing.T) {
	prevTeam, prevApp := event.Team, event.AppID
	event.Team, event.AppID = "TTEST", "ATEST"
	defer func() { event.Team, event.AppID = prevTeam, prevApp }()
	for motor, pick := range map[string]string{"codex": "gpt-9-luna", "claude": "claude-opus-9-6"} {
		for _, inThread := range []bool{false, true} {
			t.Run(fmt.Sprint(motor, inThread), func(t *testing.T) {
				db, dir, _ := panelFixture(t)
				ctx := context.Background()
				r := Runtime{Root: dir, DB: db}
				reads := 0
				list := func(_ context.Context, m string) ([]engine.Model, error) {
					reads++
					return map[string][]engine.Model{"codex": sampleCodex, "claude": sampleClaude}[m], nil
				}
				if _, err := db.Exec("DELETE FROM jobs; INSERT OR REPLACE INTO config VALUES('motor',?)", motor); err != nil {
					t.Fatal(err)
				}
				id := int64(10)
				send := func(text, thread string, extra Event) (int64, string) {
					id++
					e := Event{"kind": "request", "user": event.Owner, "channel": event.BotDM, "text": text, "ts": fmt.Sprintf("17770000%02d.000001", id)}
					if thread != "" {
						e["thread_ts"] = thread
					}
					for k, v := range extra {
						e[k] = v
					}
					if _, err := db.Exec("INSERT INTO jobs(id,event_key,event,kind,conversation,status,motor,created,updated) VALUES(?,?,?,'request',?,'pending',?,1,1)", id, event.Key(e), base.JSON(e), event.Conversation(e), motor); err != nil {
						t.Fatal(err)
					}
					panelDo(t, db, func(tx *sql.Tx) error { return classify(tx, id, e, 1) })
					if err := models.Complete(ctx, r.DB, steerModelChange, list); err != nil {
						t.Fatal(err)
					}
					var status string
					if err := db.QueryRow("SELECT status FROM jobs WHERE id=?", id).Scan(&status); err != nil {
						t.Fatal(err)
					}
					return id, status
				}
				model := func(id int64) (m string) {
					if err := db.QueryRow("SELECT coalesce(model,'') FROM jobs WHERE id=?", id).Scan(&m); err != nil {
						t.Fatal(err)
					}
					return
				}
				const topic = "1776000000.000001"
				thread := ""
				if inThread {
					thread = topic
				}
				first, status := send("modelos", thread, nil)
				if status != "ready" || reads != 1 {
					t.Fatal(status, reads)
				}
				var post slack.Post
				if _, err := deliverOne(ctx, db, func(_ context.Context, p slack.Post) (slack.Receipt, error) {
					post = p
					return slack.Receipt{OK: true, TS: "1777000099.000001"}, nil
				}, time.Now); err != nil {
					t.Fatal(err)
				}
				var button Event
				for _, row := range post.Blocks[1:] {
					for _, b := range base.Items(row["elements"]) {
						if strings.Contains(b.Str("value"), pick) {
							button = b
							button["block_id"] = row["block_id"]
						}
					}
				}
				if button == nil || !strings.Contains(post.Text, "Em uso:") {
					t.Fatal(base.JSON(post.Blocks))
				}
				button["action_ts"] = fmt.Sprintf("%.6f", store.Now())
				payload := func(b Event) Event {
					return Event{"type": "block_actions", "team": Event{"id": event.Team}, "api_app_id": event.AppID, "user": Event{"id": event.Owner}, "channel": Event{"id": event.BotDM}, "message": Event{"ts": "1777000099.000001", "user": event.BotUser}, "container": Event{"type": "message", "channel_id": event.BotDM, "message_ts": "1777000099.000001"}, "actions": []Event{b}}
				}
				forged := base.Parse(base.JSON(button))
				forged["value"] = "modelo outro sempre"
				if menuClick(ctx, db, payload(forged)) != nil {
					t.Fatal("accepted a model that was not offered")
				}
				click := menuClick(ctx, db, payload(button))
				if click == nil {
					t.Fatal("click refused")
				}
				click["ts"] = "1777000098.000001"
				if _, status = send(click.Str("text"), click.Str("thread_ts"), click); status != "ready" {
					t.Fatal(status)
				}
				same, _ := send("faz uma coisa", topic, nil)
				other, _ := send("faz outra coisa", "", nil)
				wantSame, wantOther := pick, pick
				if inThread {
					wantOther = ""
				}
				if model(same) != wantSame || model(other) != wantOther {
					t.Fatal(model(same), model(other), first)
				}
				if _, status = send("modelo padrão", thread, nil); status != "ready" {
					t.Fatal(status)
				}
				if again, _ := send("mais uma", topic, nil); model(again) != "" {
					t.Fatal("default not restored", model(again))
				}
			})
		}
	}
}

func TestModelAnswers(t *testing.T) {
	db := fixture(t)
	e := Event{"kind": "request", "user": event.Owner, "channel": event.BotDM, "ts": "1.1"}
	panelDo(t, db, func(tx *sql.Tx) error {
		if err := models.Save(tx, "codex", sampleCodex); err != nil {
			return err
		}
		e["text"] = "modelo astra"
		body, items, err := models.Answer(tx, steerModelChange, 1, e, "claude", sampleClaude)
		if err != nil || !strings.Contains(body, "Não achei astra") || !strings.Contains(body, "motor codex antes") || len(items) != len(sampleClaude)+1 {
			t.Fatal(body, err)
		}
		if body, _, _ = models.Answer(tx, steerModelChange, 1, e, "claude", nil); !strings.Contains(body, "Não consegui consultar") {
			t.Fatal(body)
		}
		// Without the access, another person changes nothing.
		e["kind"], e["user"], e["text"] = "bot_mention", "UOUTRA0001", "modelo opus sempre"
		if body, _, _ = models.Answer(tx, steerModelChange, 1, e, "claude", sampleClaude); !strings.Contains(body, "Só o proprietário") || store.Conf(tx, "model_claude", "") != "" {
			t.Fatal(body)
		}
		return nil
	})
}

func TestSubagentModel(t *testing.T) {
	for text, want := range map[string]string{
		"modelo subagentes": "|", "modelo subagentes sonnet": "sonnet|", "modelo dos subagentes opus aqui": "opus|aqui", "modelo subagente padrão sempre.": "padrão|sempre", "modelo subagentes status": "status|", "modelo subagentes sempre": "|sempre",
	} {
		key, m := matchCommand(text)
		if key != "submodel" {
			t.Error(text, key)
			continue
		}
		if slot, m := models.Target(key, "codex", m); slot != "codex"+models.Subagents || m[2]+"|"+m[3] != want {
			t.Error(text, slot, m)
		}
	}
	if key, _ := matchCommand("modelo subagentes do projeto novo"); key != "" {
		t.Error("plain text taken as a command", key)
	}
	db := fixture(t)
	if _, err := db.Exec("DELETE FROM jobs; INSERT OR REPLACE INTO config VALUES('motor','claude')"); err != nil {
		t.Fatal(err)
	}
	r, id := Runtime{DB: db}, int64(20)
	send := func(text, thread string, who Event) string {
		id++
		e := Event{"kind": "request", "user": event.Owner, "channel": event.BotDM, "text": text, "ts": fmt.Sprintf("17770000%02d.000001", id)}
		if thread != "" {
			e["thread_ts"] = thread
		}
		for k, v := range who {
			e[k] = v
		}
		if _, err := db.Exec("INSERT INTO jobs(id,event_key,event,kind,conversation,status,motor,created,updated) VALUES(?,?,?,'request',?,'pending','claude',1,1)", id, event.Key(e), base.JSON(e), event.Conversation(e)); err != nil {
			t.Fatal(err)
		}
		panelDo(t, db, func(tx *sql.Tx) error { return classify(tx, id, e, 1) })
		if err := models.Complete(context.Background(), r.DB, steerModelChange, func(_ context.Context, motor string) ([]engine.Model, error) {
			if motor != "claude" {
				t.Fatal("asked", motor)
			}
			return sampleClaude, nil
		}); err != nil {
			t.Fatal(err)
		}
		var status, body string
		if err := db.QueryRow("SELECT status,coalesce(response,'') FROM jobs WHERE id=?", id).Scan(&status, &body); err != nil || status != "ready" && who == nil {
			t.Fatal(text, status, err)
		}
		return body
	}
	const topic = "1776000000.000001"
	here := event.Conversation(Event{"kind": "request", "user": event.Owner, "channel": event.BotDM, "ts": "9.1", "thread_ts": topic})
	is := func(step, inTopic, elsewhere string) {
		t.Helper()
		if a, b := models.Subagent(db, here, "claude"), models.Subagent(db, "outra", "claude"); a != inTopic || b != elsewhere || models.Subagent(db, here, "codex") != "" {
			t.Fatal(step, a, b)
		}
	}
	is("no choice", "", "")
	send("modelo subagentes haiku", "", nil)
	is("general", "haiku", "haiku")
	send("modelo subagentes opus", topic, nil)
	is("thread", "opus", "haiku")
	if out := send("modelo subagentes status", topic, nil); !strings.Contains(out, "Nesta conversa: Opus 9.5") || !strings.Contains(out, "geral: Haiku 9") {
		t.Fatal(out)
	}
	send("modelo subagentes padrão", topic, nil)
	is("thread undone", "haiku", "haiku")
	if out := send("modelo subagentes", topic, nil); !strings.Contains(out, "Em uso: Haiku 9") {
		t.Fatal(out)
	}
	var items string
	if err := db.QueryRow("SELECT json_extract(event,'$._models') FROM jobs WHERE id=?", id).Scan(&items); err != nil {
		t.Fatal(err)
	}
	blocks := base.JSON(models.Blocks(id, "x", base.Items(base.Parse(`{"m":` + items + `}`)["m"])))
	if !strings.Contains(blocks, `"modelo subagentes opus aqui"`) {
		t.Fatal(blocks)
	}
	// The delegated access covers the model of the request only.
	if _, err := db.Exec("INSERT INTO access_grants(user,capability,created,expires_at) VALUES('UOUTRA0001','modelo',1,0)"); err != nil {
		t.Fatal(err)
	}
	send("modelo subagentes opus sempre", "", Event{"kind": "bot_dm", "user": "UOUTRA0001", "channel": "DOUTRA0001"})
	is("only the owner", "haiku", "haiku")
	send("modelo subagentes padrão sempre", topic, nil)
	is("general undone", "", "")
	// The model of the request never changes.
	if models.Topic(db, here, "claude") != "" {
		t.Fatal("changed the request")
	}
}

// Each engine keeps its own choice, and nobody having chosen means the model of
// the request.
func TestHelperModelsByEngine(t *testing.T) {
	db := fixture(t)
	if _, err := db.Exec("INSERT OR REPLACE INTO config VALUES('model_claude:sub','haiku'),('model_codex:plan','gpt-9-astra')"); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ motor, sub, plan string }{{"claude", "haiku", ""}, {"codex", "", "gpt-9-astra"}} {
		if sub, plan := models.Subagent(db, "x", c.motor), models.Planner(db, "x", c.motor); sub != c.sub || plan != c.plan {
			t.Fatal(c.motor, sub, plan)
		}
		if out := models.Status(db, "x", c.motor); !strings.Contains(out, "Subagentes nesta conversa") || !strings.Contains(out, "o mesmo do pedido") {
			t.Fatal(out)
		}
	}
}
