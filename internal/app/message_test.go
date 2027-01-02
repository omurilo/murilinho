package app

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"murilinho/internal/approval"
	"murilinho/internal/attachment"
	"murilinho/internal/base"
	"murilinho/internal/engine"
	"murilinho/internal/message"
	"murilinho/internal/reminder"
	"murilinho/internal/slack"
)

type sentCall struct {
	identity, method string
	params           Event
}

func messageFixture(t *testing.T, mode string) (*message.Messenger, *[]sentCall, *[]Event) {
	t.Helper()
	db, _, e := panelFixture(t)
	if _, err := db.Exec("INSERT INTO job_runs(id,job_id,worker,started,heartbeat,stage) VALUES(5,1,0,1,1,'x'); UPDATE jobs SET status='running' WHERE id=1; INSERT OR REPLACE INTO config VALUES('permission_mode','" + mode + "')"); err != nil {
		t.Fatal(err)
	}
	calls, asked := &[]sentCall{}, &[]Event{}
	m := &message.Messenger{DB: db, Job: 1, Run: 5, Origin: e}
	m.API = func(_ context.Context, identity, method string, p map[string]any) (Event, error) {
		*calls = append(*calls, sentCall{identity, method, Event(p)})
		switch method {
		case "users.info":
			return Event{"user": Event{"real_name": "Maria Teste"}}, nil
		case "conversations.info":
			if p["channel"] == "DSEMDONO01" {
				return nil, &slack.Problem{Code: "channel_not_found"}
			}
			return Event{"channel": Event{"name": "geral", "user": "UMARIA001"}}, nil
		case "conversations.open":
			return Event{"channel": Event{"id": "DABERTA01"}}, nil
		case "chat.getPermalink":
			return nil, &slack.Problem{Code: "missing_scope"}
		}
		return Event{"ok": true, "ts": "1700000000.000001"}, nil
	}
	m.Approve = func(p Event) bool { *asked = append(*asked, p); return true }
	return m, calls, asked
}
func posts(calls []sentCall) (out []sentCall) {
	for _, c := range calls {
		if strings.HasPrefix(c.method, "chat.") && c.method != "chat.getPermalink" {
			out = append(out, c)
		}
	}
	return
}
func sendRequest(input Event) Event { return Event{"tool": message.Send, "input": input} }

func TestMessageSend(t *testing.T) {
	m, calls, asked := messageFixture(t, engine.ModeRisk)
	out, err := m.Handle(context.Background(), 3, sendRequest(Event{"destino": "UMARIA001", "texto": " oi ", "thread_ts": "1700000000.000009"}))
	sent := posts(*calls)
	if err != nil || !strings.Contains(out, "enviada") || len(*asked) != 1 || len(sent) != 1 {
		t.Fatal(out, err, len(*asked), sent)
	}
	p := sent[0].params
	if sent[0].identity != "bot_token" || p["channel"] != "DABERTA01" || p["text"] != "oi" || p["thread_ts"] != "1700000000.000009" || p["client_msg_id"] != slack.MessageID("outgoing:3") {
		t.Fatal(sent)
	}
	// The conversation is opened only after the approval.
	*calls = nil
	m.Approve = func(Event) bool {
		for _, c := range *calls {
			if !base.In(c.method, "users.info", "conversations.info") {
				t.Error("acted before approval", c.method)
			}
		}
		return false
	}
	if _, err = m.Handle(context.Background(), 4, sendRequest(Event{"destino": "UMARIA001", "texto": "oi"})); err == nil || len(posts(*calls)) != 0 || !strings.Contains(err.Error(), "Nada foi enviado") {
		t.Fatal(err, *calls)
	}
}

func TestMessageAuthority(t *testing.T) {
	grant := func(db *sql.DB) {
		if _, err := db.Exec("INSERT INTO task_authorizations(job_id,proposal,scope,status,created,expires_at,actor,source,provider_run_id) VALUES(1,'{}',?,'consumed',1,2,'x',?,5)", approval.ToolScope, approval.RunSource); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		mode, as string
		run      bool
		asks     int
	}{
		{engine.ModeAsk, "bot", false, 1}, {engine.ModeRisk, "bot", false, 1}, {engine.ModeRisk, "bot", true, 0},
		{engine.ModeRisk, "dono", true, 1}, {engine.ModeAsk, "dono", true, 1}, {engine.ModeAdmin, "dono", false, 0},
	} {
		m, calls, asked := messageFixture(t, tc.mode)
		if tc.run {
			grant(m.DB)
		}
		_, err := m.Handle(context.Background(), 1, sendRequest(Event{"destino": "CGERAL0001", "texto": "oi", "como": tc.as}))
		want := map[string]string{"bot": "bot_token", "dono": "token_send"}[tc.as]
		sent := posts(*calls)
		if err != nil || len(*asked) != tc.asks || len(sent) != 1 || sent[0].identity != want {
			t.Error(tc, err, len(*asked), sent)
		}
	}
}

func TestMessageRefusals(t *testing.T) {
	m, calls, asked := messageFixture(t, engine.ModeAdmin)
	m.Origin = Event{"channel": "CORIGEM001", "thread_ts": "1700000000.000001", "ts": "1700000000.000002"}
	for name, request := range map[string]Event{
		"nome":       sendRequest(Event{"destino": "maria", "texto": "oi"}),
		"vazia":      sendRequest(Event{"destino": "CGERAL0001", "texto": " "}),
		"longa":      sendRequest(Event{"destino": "CGERAL0001", "texto": strings.Repeat("a", message.Limit+1)}),
		"identidade": sendRequest(Event{"destino": "CGERAL0001", "texto": "oi", "como": "outro"}),
		"thread":     sendRequest(Event{"destino": "CGERAL0001", "texto": "oi", "thread_ts": "ontem"}),
		"credencial": sendRequest(Event{"destino": "CGERAL0001", "texto": "xoxb-" + strings.Repeat("1", 20)}),
		"duplicada":  sendRequest(Event{"destino": "CORIGEM001", "texto": "oi", "thread_ts": "1700000000.000001"}),
		"conversa":   sendRequest(Event{"destino": "DSEMDONO01", "texto": "oi"}),
		"edicao":     {"tool": message.Edit, "input": Event{"canal": "UMARIA001", "ts": "1700000000.000001", "texto": "oi"}},
		"sem ts":     {"tool": message.Edit, "input": Event{"canal": "CGERAL0001", "texto": "oi"}},
		"ferramenta": {"tool": "apagar", "input": Event{}},
	} {
		if out, err := m.Handle(context.Background(), 1, request); err == nil {
			t.Error(name, out)
		}
	}
	if len(posts(*calls)) != 0 || len(*asked) != 0 {
		t.Fatal(*calls)
	}
	if _, err := m.Handle(context.Background(), 1, Event{"tool": message.Edit, "input": Event{"canal": "CGERAL0001", "ts": "1700000000.000001", "texto": "novo"}}); err != nil {
		t.Fatal(err)
	}
	if sent := posts(*calls); len(sent) != 1 || sent[0].method != "chat.update" || sent[0].params["ts"] != "1700000000.000001" || sent[0].params["client_msg_id"] != nil {
		t.Fatal(sent)
	}
}

func TestMessageProblem(t *testing.T) {
	for _, err := range []error{errors.New("slack:network"), errors.New("slack:http_error"), &slack.Problem{Code: "internal_error"}} {
		if s := message.Problem(err).Error(); !strings.Contains(s, "pode ter saído") {
			t.Error(err, s)
		}
	}
	for _, err := range []error{errors.New("slack:credential_unavailable"), &slack.Problem{Code: "not_in_channel"}} {
		if s := message.Problem(err).Error(); !strings.Contains(s, "Nada foi enviado") {
			t.Error(err, s)
		}
	}
	s := slack.Client{Root: t.TempDir()}
	for _, method := range []string{"conversations.history", "chat.delete", "files.delete"} {
		if _, err := s.Do(context.Background(), "token_send", method, nil); err == nil || err.Error() != "slack:invalid_scope" {
			t.Error(method, err)
		}
	}
}

func TestMessageNotice(t *testing.T) {
	text := strings.Repeat("ã", message.Limit-20) + " <!here> fim"
	p := Event{"target": "UMARIA001", "person": "UMARIA001", "where": "Maria Teste", "as": "dono", "text": text}
	label, raw := approval.Details(approval.MessageMethod, p)
	msg := approval.Notice(label, raw, strings.Repeat("pedido ", 60), 123456, 123456, 90)
	if n := len([]rune(msg)); n > 3000 {
		t.Fatal("Slack would refuse the approval", n)
	}
	for _, want := range []string{"EM SEU NOME", "notifica um grupo", "Para: <@UMARIA001>", text} {
		if !strings.Contains(msg, want) {
			t.Error("missing", want[:min(20, len(want))])
		}
	}
	if approval.MessageTarget(p) != "Destino: <@UMARIA001>" || approval.MessageTarget(Event{"target": "CGERAL0001"}) != "Destino: <#CGERAL0001>" || approval.MessageTarget(Event{"target": "x> <!here"}) != "" {
		t.Fatal("mention")
	}
	if blocks := approval.Buttons(msg, approval.MessageTarget(p), 9, true, true); len(blocks) != 3 || base.Map(blocks[1]["text"])["type"] != "mrkdwn" {
		t.Fatal(blocks)
	}
	if !message.IsTool(engine.ClaudeTool, "mcp__"+message.Server+"__"+message.Send) || message.IsTool(engine.ClaudeTool, "mcp__outro__"+message.Send) || message.IsTool(engine.ClaudeTool, "mcp__"+message.Server+"__apagar") || message.IsTool(engine.CodexCommand, "mcp__"+message.Server+"__"+message.Send) {
		t.Fatal("tool match")
	}
}

func TestMessageFind(t *testing.T) {
	m, _, _ := messageFixture(t, engine.ModeRisk)
	m.API = func(_ context.Context, _, method string, p map[string]any) (Event, error) {
		if method != "users.list" {
			return nil, &slack.Problem{Code: "missing_scope"}
		}
		if p["cursor"] == nil {
			return Event{"members": []any{Event{"id": "UJOAO00001", "real_name": "João Teste"}, Event{"id": "UANTIGO001", "real_name": "João Antigo", "deleted": true}}, "response_metadata": Event{"next_cursor": "b"}}, nil
		}
		return Event{"members": []any{Event{"id": "UJOAO00002", "real_name": "Joao Segundo"}}}, nil
	}
	out, err := m.Find(context.Background(), "@joao")
	if err != nil || !strings.Contains(out, "UJOAO00001") || !strings.Contains(out, "UJOAO00002") || strings.Contains(out, "UANTIGO001") || !strings.Contains(out, "pesquisar canais") {
		t.Fatal(out, err)
	}
	if _, err = m.Find(context.Background(), "@"); err == nil {
		t.Fatal("empty search")
	}
}

// The tool process, the queue and the controller working together.
func TestMessageRelay(t *testing.T) {
	m, calls, _ := messageFixture(t, engine.ModeAdmin)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go m.Serve(ctx)
	in, feed := io.Pipe()
	answers, out := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- message.Serve(ctx, m.DB, 5, false, in, out) }()
	reader := json.NewDecoder(answers)
	ask := func(method string, params Event) Event {
		t.Helper()
		if err := json.NewEncoder(feed).Encode(Event{"jsonrpc": "2.0", "id": method, "method": method, "params": params}); err != nil {
			t.Fatal(err)
		}
		var v Event
		if err := reader.Decode(&v); err != nil || v["id"] != method {
			t.Fatal(v, err)
		}
		return base.Map(v["result"])
	}
	if r := ask("initialize", Event{"protocolVersion": "2025-06-18"}); r["protocolVersion"] != "2025-06-18" {
		t.Fatal(r)
	}
	if r := ask("tools/list", nil); len(base.Items(r["tools"])) != 10 {
		t.Fatal(r)
	}
	r := ask("tools/call", Event{"name": message.Send, "arguments": Event{"destino": "CGERAL0001", "texto": "oi"}})
	if r["isError"] != false || !strings.Contains(fmt.Sprint(r["content"]), "enviada") || len(posts(*calls)) != 1 {
		t.Fatal(r)
	}
	feed.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// A finished execution cannot send, not even from a process left behind.
	if _, err := m.DB.Exec("UPDATE job_runs SET finished=1 WHERE id=5"); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	line := base.JSON(Event{"id": 1, "method": "tools/call", "params": Event{"name": message.Send, "arguments": Event{"destino": "CGERAL0001", "texto": "oi"}}}) + "\n"
	in2, feed2 := io.Pipe()
	go func() { _, _ = io.WriteString(feed2, line); time.Sleep(300 * time.Millisecond); feed2.Close() }()
	if err := message.Serve(ctx, m.DB, 5, false, in2, &buf); err != nil || !strings.Contains(buf.String(), "já terminou") || len(posts(*calls)) != 1 {
		t.Fatal(buf.String(), err)
	}
}

func TestHeld(t *testing.T) {
	h := &message.Pause{}
	if !h.While(func() bool { time.Sleep(20 * time.Millisecond); return h.Sum() >= 15*time.Millisecond }) || h.Sum() < 15*time.Millisecond {
		t.Fatal(h.Sum())
	}
}

func TestMessageDelete(t *testing.T) {
	m, calls, asked := messageFixture(t, engine.ModeRisk)
	api := m.API
	m.API = func(ctx context.Context, identity, method string, p map[string]any) (Event, error) {
		if method == "conversations.replies" {
			*calls = append(*calls, sentCall{identity, method, Event(p)})
			if p["ts"] == "1700000000.000009" {
				return Event{"messages": []any{map[string]any{"ts": "1700000000.000001", "text": "outra"}}}, nil
			}
			return Event{"messages": []any{map[string]any{"ts": p["ts"], "text": "aviso <!here> antigo"}}}, nil
		}
		return api(ctx, identity, method, p)
	}
	del := func(canal, ts string) Event {
		return Event{"tool": message.Delete, "input": Event{"canal": canal, "ts": ts, "como": "dono"}}
	}
	for name, request := range map[string]Event{
		"pessoa": del("UMARIA001", "1700000000.000001"),
		"sem ts": del("CGERAL0001", ""),
		"ts":     del("CGERAL0001", "ontem"),
		"outra":  del("CGERAL0001", "1700000000.000009"),
	} {
		if out, err := m.Handle(context.Background(), 1, request); err == nil || strings.Contains(err.Error(), "enviado") {
			t.Error(name, out, err)
		}
	}
	if len(posts(*calls)) != 0 || len(*asked) != 0 {
		t.Fatal(*calls)
	}
	// A grant for the whole request covers sending, never deleting.
	if _, err := m.DB.Exec("INSERT INTO task_authorizations(job_id,proposal,scope,status,created,expires_at,actor,source,provider_run_id) VALUES(1,'{}',?,'consumed',1,2,'x',?,5)", approval.ToolScope, approval.RunSource); err != nil || !approval.RunCovers(m.DB, 5, approval.MessageMethod, Event{}) {
		t.Fatal(err)
	}
	out, err := m.Handle(context.Background(), 1, del("CGERAL0001", "1700000000.000002"))
	if err != nil || !strings.Contains(out, "Mensagem apagada") {
		t.Fatal(out, err)
	}
	sent := posts(*calls)
	if len(sent) != 1 || sent[0].identity != "bot_token" || sent[0].method != "chat.delete" || sent[0].params["ts"] != "1700000000.000002" || len(sent[0].params) != 2 {
		t.Fatal(sent)
	}
	if len(*asked) != 1 || !(*asked)[0].Has("delete") || (*asked)[0].Str("as") != "bot" || (*asked)[0].Str("text") != "aviso <!here> antigo" {
		t.Fatal(*asked)
	}
	label, body := approval.MessageNotice((*asked)[0])
	if label != "APAGAR mensagem · como bot" || !strings.Contains(body, "Para: #geral (CGERAL0001)\nMensagem: 1700000000.000002\n\naviso") {
		t.Fatal(label, body)
	}
	if l, raw := approval.Details(approval.MessageMethod, (*asked)[0]); l != label || raw == "" {
		t.Fatal(l, raw)
	}
	m.Approve = func(Event) bool { return false }
	if _, err := m.Handle(context.Background(), 1, del("CGERAL0001", "1700000000.000003")); err == nil || !strings.Contains(err.Error(), "Nada foi apagado") || len(posts(*calls)) != 1 {
		t.Fatal(err, posts(*calls))
	}
	m.Approve = func(Event) bool { return true }
	m.API = func(_ context.Context, _, method string, p map[string]any) (Event, error) {
		switch method {
		case "conversations.replies":
			return Event{"messages": []any{map[string]any{"ts": p["ts"], "text": "x"}}}, nil
		case "chat.delete":
			return nil, &slack.Problem{Code: "cant_delete_message"}
		}
		return Event{"channel": Event{"name": "geral"}}, nil
	}
	if _, err := m.Handle(context.Background(), 1, del("CGERAL0001", "1700000000.000004")); err == nil || !strings.Contains(err.Error(), "do próprio bot. Nada foi apagado") {
		t.Fatal(err)
	}
	if !message.IsTool(engine.ClaudeTool, "mcp__"+message.Server+"__"+message.Delete) {
		t.Fatal("tool not recognized")
	}
}

func TestMessageFile(t *testing.T) {
	var stored []byte
	server := fileServer(t, func(w http.ResponseWriter, r *http.Request) { stored, _ = io.ReadAll(r.Body) })
	m, calls, asked := messageFixture(t, engine.ModeRisk)
	m.Root = t.TempDir()
	_, out := attachment.Folders(m.Root, 1)
	if err := os.MkdirAll(out, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(out, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("plano.html", "<html>plano</html>")
	write("chave.html", "xoxb-"+strings.Repeat("1", 20))
	inner := m.API
	m.API = func(ctx context.Context, identity, method string, p map[string]any) (Event, error) {
		if method == "files.getUploadURLExternal" {
			*calls = append(*calls, sentCall{identity, method, Event(p)})
			return Event{"ok": true, "file_id": "F1", "upload_url": server + "/up"}, nil
		}
		return inner(ctx, identity, method, p)
	}
	// A run-wide grant covers text, never a file.
	if _, err := m.DB.Exec("INSERT INTO task_authorizations(job_id,proposal,scope,status,created,expires_at,actor,source,provider_run_id) VALUES(1,'{}',?,'consumed',1,2,'x',?,5)", approval.ToolScope, approval.RunSource); err != nil {
		t.Fatal(err)
	}
	res, err := m.Handle(context.Background(), 7, sendRequest(Event{"destino": "UMARIA001", "texto": "segue", "arquivo": "plano.html", "thread_ts": "1700000000.000009"}))
	if err != nil || !strings.Contains(res, "plano.html anexado") || len(*asked) != 1 || string(stored) != "<html>plano</html>" {
		t.Fatal(res, err, len(*asked), string(stored))
	}
	if _, body := approval.MessageNotice((*asked)[0]); !strings.Contains(body, "Anexo: plano.html (1 KB)") {
		t.Fatal(body)
	}
	var order []string
	for _, c := range *calls {
		if strings.HasPrefix(c.method, "files.") || c.method == "chat.postMessage" {
			order = append(order, c.method)
			if c.identity != "bot_token" {
				t.Error(c.method, c.identity)
			}
		}
	}
	last := (*calls)[len(*calls)-1]
	if strings.Join(order, " ") != "files.getUploadURLExternal chat.postMessage files.completeUploadExternal" || last.params["channel_id"] != "DABERTA01" || last.params["thread_ts"] != "1700000000.000009" {
		t.Fatal(order, last)
	}
	// Refusals leave nothing behind.
	*calls, *asked = nil, nil
	for name, in := range map[string]Event{
		"fora":       {"destino": "UMARIA001", "texto": "oi", "arquivo": "../../token"},
		"oculto":     {"destino": "UMARIA001", "texto": "oi", "arquivo": ".env"},
		"ausente":    {"destino": "UMARIA001", "texto": "oi", "arquivo": "nada.html"},
		"credencial": {"destino": "UMARIA001", "texto": "oi", "arquivo": "chave.html"},
		"dono":       {"destino": "UMARIA001", "texto": "oi", "arquivo": "plano.html", "como": "dono"},
	} {
		if res, err := m.Handle(context.Background(), 8, sendRequest(in)); err == nil || !strings.Contains(err.Error(), "Nada foi enviado") {
			t.Error(name, res, err)
		}
	}
	if _, err := m.Handle(context.Background(), 8, Event{"tool": message.Edit, "input": Event{"canal": "CGERAL0001", "ts": "1700000000.000001", "texto": "novo", "arquivo": "plano.html"}}); err == nil {
		t.Error("edit with file")
	}
	if len(posts(*calls)) != 0 || len(*asked) != 0 {
		t.Fatal(*calls)
	}
	// Changed after the approval: nothing leaves.
	m.Approve = func(Event) bool { write("plano.html", "<html>outro</html>"); return true }
	if _, err := m.Handle(context.Background(), 9, sendRequest(Event{"destino": "UMARIA001", "texto": "oi", "arquivo": "plano.html"})); err == nil || !strings.Contains(err.Error(), "mudou") || len(posts(*calls)) != 0 {
		t.Fatal(err, *calls)
	}
	// The message left and Slack refused the file: say both.
	m.Approve = func(Event) bool { return true }
	m.API = func(ctx context.Context, identity, method string, p map[string]any) (Event, error) {
		switch method {
		case "files.getUploadURLExternal":
			return Event{"ok": true, "file_id": "F1", "upload_url": server + "/up"}, nil
		case "files.completeUploadExternal":
			return nil, &slack.Problem{Code: "not_in_channel"}
		}
		return inner(ctx, identity, method, p)
	}
	if _, err := m.Handle(context.Background(), 10, sendRequest(Event{"destino": "CGERAL0001", "texto": "oi", "arquivo": "plano.html"})); err == nil || !strings.Contains(err.Error(), "Mensagem enviada") || !strings.Contains(err.Error(), "não foi") || strings.Contains(err.Error(), "Nada foi enviado") {
		t.Fatal(err)
	}
}

// The tool server runs as its own process, without the identity of the
// profile. This runs the real one: in the test process the owner is loaded.
func TestToolServerProcess(t *testing.T) {
	db, root, _ := panelFixture(t)
	if _, err := db.Exec("INSERT INTO job_runs(id,job_id,worker,started,heartbeat,stage) VALUES(5,1,0,1,1,'x')"); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "murilinho")
	if out, err := exec.Command("go", "build", "-o", bin, "../../cmd/murilinho").CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	for only, want := range map[bool]int{false: 10, true: 3} {
		args := message.Command(bin, root, 5, only)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		cmd := exec.CommandContext(ctx, args[0], args[1:]...)
		cmd.Stdin = strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}` + "\n")
		out, err := cmd.Output()
		cancel()
		if err != nil {
			t.Fatal(only, err)
		}
		tools := base.Items(obj(base.Parse(string(out))["result"])["tools"])
		names := base.JSON(tools)
		if len(tools) != want || strings.Contains(names, `"`+message.Send+`"`) == only || strings.Contains(names, `"`+reminder.Set+`"`) == only {
			t.Fatal(only, len(tools), names)
		}
	}
}
