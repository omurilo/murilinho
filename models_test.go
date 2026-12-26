package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var sampleCodex = []engineModel{{"gpt-9.2-astra", "GPT-9.2-Astra", "Capaz"}, {"gpt-9.1-astra", "GPT-9.1-Astra", ""}, {"gpt-9.1-sol", "GPT-9.1-Sol", "Rápido"}, {"gpt-9-sol", "GPT-9-Sol", ""}, {"gpt-9-luna", "GPT-9-Luna", ""}}
var sampleClaude = []engineModel{{"opus", "Opus 9.5", ""}, {"claude-opus-9-6", "Opus 9.6", ""}, {"sonnet[1m]", "Sonnet 9 (1M)", ""}, {"haiku", "Haiku 9", ""}}

func TestFindModel(t *testing.T) {
	for _, c := range []struct {
		list       []engineModel
		name, want string
	}{
		{sampleCodex, "astra", "gpt-9.2-astra"}, {sampleCodex, "sol", "gpt-9.1-sol"}, {sampleCodex, "gpt-9-sol", "gpt-9-sol"}, {sampleCodex, "9.1-astra", "gpt-9.1-astra"}, {sampleCodex, "GPT-9-Luna", "gpt-9-luna"},
		{sampleClaude, "opus", "opus"}, {sampleClaude, "opus-9.6", "claude-opus-9-6"}, {sampleClaude, "sonnet[1m]", "sonnet[1m]"}, {sampleClaude, "claude-opus-9-6", "claude-opus-9-6"},
		{sampleCodex, "opus", ""}, {sampleCodex, "so", ""}, {sampleCodex, "", ""}, {nil, "sol", ""}, {sampleClaude, "opu", ""},
	} {
		if m, _ := findModel(c.list, c.name); m.ID != c.want {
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
	if runModel(db, "codex", "") != codexFallback || runModel(db, "claude", "") != "" {
		t.Fatal("before the first list")
	}
	panelDo(t, db, func(tx *sql.Tx) error {
		return errors.Join(saveModels(tx, "codex", sampleCodex), saveModels(tx, "claude", sampleClaude))
	})
	for _, c := range [][3]string{{"codex", "", "gpt-9.1-sol"}, {"codex", "gpt-9-luna", "gpt-9-luna"}, {"codex", "opus", "gpt-9.1-sol"}, {"codex", "claude-opus-9-6", "gpt-9.1-sol"}, {"claude", "gpt-6.2-sol", ""}, {"claude", "haiku", "haiku"}, {"claude", "", ""}} {
		if got := runModel(db, c[0], c[1]); got != c[2] {
			t.Error(c, got)
		}
	}
	for model, want := range map[string]string{"": "", "opus": "--model opus", "x; rm": ""} {
		args := strings.Join(providerArgs(ProviderRequest{Motor: "claude", Model: model}), " ")
		if want == "" && strings.Contains(args, "--model") || !strings.Contains(args, want) {
			t.Error(model, args)
		}
	}
}

// From the list to the button to the next request, for both engines.
func TestModelSelection(t *testing.T) {
	prevTeam, prevApp := slackTeam, botAppID
	slackTeam, botAppID = "TTEST", "ATEST"
	defer func() { slackTeam, botAppID = prevTeam, prevApp }()
	for motor, pick := range map[string]string{"codex": "gpt-9-luna", "claude": "claude-opus-9-6"} {
		for _, inThread := range []bool{false, true} {
			t.Run(fmt.Sprint(motor, inThread), func(t *testing.T) {
				db, dir, _ := panelFixture(t)
				ctx := context.Background()
				r := Runtime{Root: dir, DB: db}
				reads := 0
				list := func(_ context.Context, m string) ([]engineModel, error) {
					reads++
					return map[string][]engineModel{"codex": sampleCodex, "claude": sampleClaude}[m], nil
				}
				if _, err := db.Exec("DELETE FROM jobs; INSERT OR REPLACE INTO config VALUES('motor',?)", motor); err != nil {
					t.Fatal(err)
				}
				id := int64(10)
				send := func(text, thread string, extra Event) (int64, string) {
					id++
					e := Event{"kind": "request", "user": owner, "channel": botDM, "text": text, "ts": fmt.Sprintf("17770000%02d.000001", id)}
					if thread != "" {
						e["thread_ts"] = thread
					}
					for k, v := range extra {
						e[k] = v
					}
					if _, err := db.Exec("INSERT INTO jobs(id,event_key,event,kind,conversation,status,motor,created,updated) VALUES(?,?,?,'request',?,'pending',?,1,1)", id, e.key(), panelJSON(e), e.conversation(), motor); err != nil {
						t.Fatal(err)
					}
					panelDo(t, db, func(tx *sql.Tx) error { return classify(tx, id, e, 1) })
					if err := r.completeModels(ctx, list); err != nil {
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
				var post SlackPost
				if _, err := deliverOne(ctx, db, func(_ context.Context, p SlackPost) (Receipt, error) {
					post = p
					return Receipt{OK: true, TS: "1777000099.000001"}, nil
				}, time.Now); err != nil {
					t.Fatal(err)
				}
				var button Event
				for _, row := range post.Blocks[1:] {
					for _, b := range slackItems(row["elements"]) {
						if strings.Contains(b.str("value"), pick) {
							button = b
							button["block_id"] = row["block_id"]
						}
					}
				}
				if button == nil || !strings.Contains(post.Text, "Em uso:") {
					t.Fatal(panelJSON(post.Blocks))
				}
				button["action_ts"] = fmt.Sprintf("%.6f", panelNow())
				payload := func(b Event) Event {
					return Event{"type": "block_actions", "team": Event{"id": slackTeam}, "api_app_id": botAppID, "user": Event{"id": owner}, "channel": Event{"id": botDM}, "message": Event{"ts": "1777000099.000001", "user": botUser}, "container": Event{"type": "message", "channel_id": botDM, "message_ts": "1777000099.000001"}, "actions": []Event{b}}
				}
				forged := panelDecode(panelJSON(button))
				forged["value"] = "modelo outro sempre"
				if menuClick(ctx, db, payload(forged)) != nil {
					t.Fatal("accepted a model that was not offered")
				}
				click := menuClick(ctx, db, payload(button))
				if click == nil {
					t.Fatal("click refused")
				}
				click["ts"] = "1777000098.000001"
				if _, status = send(click.str("text"), click.str("thread_ts"), click); status != "ready" {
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
	e := Event{"kind": "request", "user": owner, "channel": botDM, "ts": "1.1"}
	panelDo(t, db, func(tx *sql.Tx) error {
		if err := saveModels(tx, "codex", sampleCodex); err != nil {
			return err
		}
		e["text"] = "modelo astra"
		body, items, err := modelAnswer(tx, 1, e, "claude", sampleClaude)
		if err != nil || !strings.Contains(body, "Não achei astra") || !strings.Contains(body, "motor codex antes") || len(items) != len(sampleClaude)+1 {
			t.Fatal(body, err)
		}
		if body, _, _ = modelAnswer(tx, 1, e, "claude", nil); !strings.Contains(body, "Não consegui consultar") {
			t.Fatal(body)
		}
		// Without the access, another person changes nothing.
		e["kind"], e["user"], e["text"] = "bot_mention", "UOUTRA0001", "modelo opus sempre"
		if body, _, _ = modelAnswer(tx, 1, e, "claude", sampleClaude); !strings.Contains(body, "Só o proprietário") || getConf(tx, "model_claude", "") != "" {
			t.Fatal(body)
		}
		return nil
	})
}

func TestModelLists(t *testing.T) {
	dir := t.TempDir()
	bin := func(name, body string) []string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0700); err != nil {
			t.Fatal(err)
		}
		return []string{p}
	}
	claude := bin("claude", `read x; echo '{"type":"system"}'; echo '{"type":"control_response","response":{"subtype":"success","request_id":"models","response":{"models":[{"value":"default","displayName":"Default"},{"value":"opus","displayName":"Opus 9"},{"value":"a b; rm","displayName":"ruim"}]}}}'; cat >/dev/null`)
	if got, err := claudeModels(context.Background(), claude); err != nil || len(got) != 1 || got[0].ID != "opus" {
		t.Fatal(got, err)
	}
	codex := bin("codex", `read a; echo '{"id":1,"result":{}}'; read b; read c; echo '{"id":2,"result":{"data":[{"model":"gpt-9-sol","displayName":"Sol"},{"model":"gpt-x","hidden":true}],"nextCursor":"n"}}'; read d; echo '{"id":3,"result":{"data":[{"id":"gpt-9-luna"}],"nextCursor":null}}'; cat >/dev/null`)
	if got, err := codexModels(context.Background(), codex); err != nil || len(got) != 2 || got[1].ID != "gpt-9-luna" {
		t.Fatal(got, err)
	}
	if _, err := claudeModels(context.Background(), bin("mudo", "exit 1")); err == nil {
		t.Fatal("no answer must be an error")
	}
}
