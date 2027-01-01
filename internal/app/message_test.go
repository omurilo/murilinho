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
)

type sentCall struct {
	identity, method string
	params           Event
}

func messageFixture(t *testing.T, mode string) (*messenger, *[]sentCall, *[]Event) {
	t.Helper()
	db, _, e := panelFixture(t)
	if _, err := db.Exec("INSERT INTO job_runs(id,job_id,worker,started,heartbeat,stage) VALUES(5,1,0,1,1,'x'); UPDATE jobs SET status='running' WHERE id=1; INSERT OR REPLACE INTO config VALUES('permission_mode','" + mode + "')"); err != nil {
		t.Fatal(err)
	}
	calls, asked := &[]sentCall{}, &[]Event{}
	m := &messenger{db: db, job: 1, run: 5, origin: e}
	m.api = func(_ context.Context, identity, method string, p map[string]any) (Event, error) {
		*calls = append(*calls, sentCall{identity, method, Event(p)})
		switch method {
		case "users.info":
			return Event{"user": Event{"real_name": "Maria Teste"}}, nil
		case "conversations.info":
			if p["channel"] == "DSEMDONO01" {
				return nil, &slackProblem{Code: "channel_not_found"}
			}
			return Event{"channel": Event{"name": "geral", "user": "UMARIA001"}}, nil
		case "conversations.open":
			return Event{"channel": Event{"id": "DABERTA01"}}, nil
		case "chat.getPermalink":
			return nil, &slackProblem{Code: "missing_scope"}
		}
		return Event{"ok": true, "ts": "1700000000.000001"}, nil
	}
	m.approve = func(p Event) bool { *asked = append(*asked, p); return true }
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
func sendRequest(input Event) Event { return Event{"tool": messageSend, "input": input} }

func TestMessageSend(t *testing.T) {
	m, calls, asked := messageFixture(t, modeRisk)
	out, err := m.handle(context.Background(), 3, sendRequest(Event{"destino": "UMARIA001", "texto": " oi ", "thread_ts": "1700000000.000009"}))
	sent := posts(*calls)
	if err != nil || !strings.Contains(out, "enviada") || len(*asked) != 1 || len(sent) != 1 {
		t.Fatal(out, err, len(*asked), sent)
	}
	p := sent[0].params
	if sent[0].identity != "bot_token" || p["channel"] != "DABERTA01" || p["text"] != "oi" || p["thread_ts"] != "1700000000.000009" || p["client_msg_id"] != clientMessageID("outgoing:3") {
		t.Fatal(sent)
	}
	// The conversation is opened only after the approval.
	*calls = nil
	m.approve = func(Event) bool {
		for _, c := range *calls {
			if !panelIn(c.method, "users.info", "conversations.info") {
				t.Error("acted before approval", c.method)
			}
		}
		return false
	}
	if _, err = m.handle(context.Background(), 4, sendRequest(Event{"destino": "UMARIA001", "texto": "oi"})); err == nil || len(posts(*calls)) != 0 || !strings.Contains(err.Error(), "Nada foi enviado") {
		t.Fatal(err, *calls)
	}
}

func TestMessageAuthority(t *testing.T) {
	grant := func(db *sql.DB) {
		if _, err := db.Exec("INSERT INTO task_authorizations(job_id,proposal,scope,status,created,expires_at,actor,source,provider_run_id) VALUES(1,'{}',?,'consumed',1,2,'x',?,5)", nativeScope, runSource); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		mode, as string
		run      bool
		asks     int
	}{
		{modeAsk, "bot", false, 1}, {modeRisk, "bot", false, 1}, {modeRisk, "bot", true, 0},
		{modeRisk, "dono", true, 1}, {modeAsk, "dono", true, 1}, {modeAdmin, "dono", false, 0},
	} {
		m, calls, asked := messageFixture(t, tc.mode)
		if tc.run {
			grant(m.db)
		}
		_, err := m.handle(context.Background(), 1, sendRequest(Event{"destino": "CGERAL0001", "texto": "oi", "como": tc.as}))
		want := map[string]string{"bot": "bot_token", "dono": "token_send"}[tc.as]
		sent := posts(*calls)
		if err != nil || len(*asked) != tc.asks || len(sent) != 1 || sent[0].identity != want {
			t.Error(tc, err, len(*asked), sent)
		}
	}
}

func TestMessageRefusals(t *testing.T) {
	m, calls, asked := messageFixture(t, modeAdmin)
	m.origin = Event{"channel": "CORIGEM001", "thread_ts": "1700000000.000001", "ts": "1700000000.000002"}
	for name, request := range map[string]Event{
		"nome":       sendRequest(Event{"destino": "maria", "texto": "oi"}),
		"vazia":      sendRequest(Event{"destino": "CGERAL0001", "texto": " "}),
		"longa":      sendRequest(Event{"destino": "CGERAL0001", "texto": strings.Repeat("a", messageLimit+1)}),
		"identidade": sendRequest(Event{"destino": "CGERAL0001", "texto": "oi", "como": "outro"}),
		"thread":     sendRequest(Event{"destino": "CGERAL0001", "texto": "oi", "thread_ts": "ontem"}),
		"credencial": sendRequest(Event{"destino": "CGERAL0001", "texto": "xoxb-" + strings.Repeat("1", 20)}),
		"duplicada":  sendRequest(Event{"destino": "CORIGEM001", "texto": "oi", "thread_ts": "1700000000.000001"}),
		"conversa":   sendRequest(Event{"destino": "DSEMDONO01", "texto": "oi"}),
		"edicao":     {"tool": messageEdit, "input": Event{"canal": "UMARIA001", "ts": "1700000000.000001", "texto": "oi"}},
		"sem ts":     {"tool": messageEdit, "input": Event{"canal": "CGERAL0001", "texto": "oi"}},
		"ferramenta": {"tool": "apagar", "input": Event{}},
	} {
		if out, err := m.handle(context.Background(), 1, request); err == nil {
			t.Error(name, out)
		}
	}
	if len(posts(*calls)) != 0 || len(*asked) != 0 {
		t.Fatal(*calls)
	}
	if _, err := m.handle(context.Background(), 1, Event{"tool": messageEdit, "input": Event{"canal": "CGERAL0001", "ts": "1700000000.000001", "texto": "novo"}}); err != nil {
		t.Fatal(err)
	}
	if sent := posts(*calls); len(sent) != 1 || sent[0].method != "chat.update" || sent[0].params["ts"] != "1700000000.000001" || sent[0].params["client_msg_id"] != nil {
		t.Fatal(sent)
	}
}

func TestMessageProblem(t *testing.T) {
	for _, err := range []error{errors.New("slack:network"), errors.New("slack:http_error"), &slackProblem{Code: "internal_error"}} {
		if s := messageProblem(err).Error(); !strings.Contains(s, "pode ter saído") {
			t.Error(err, s)
		}
	}
	for _, err := range []error{errors.New("slack:credential_unavailable"), &slackProblem{Code: "not_in_channel"}} {
		if s := messageProblem(err).Error(); !strings.Contains(s, "Nada foi enviado") {
			t.Error(err, s)
		}
	}
	s := Slack{Root: t.TempDir()}
	for _, method := range []string{"conversations.history", "chat.delete", "files.delete"} {
		if _, err := s.request(context.Background(), "token_send", method, nil); err == nil || err.Error() != "slack:invalid_scope" {
			t.Error(method, err)
		}
	}
}

func TestMessageNotice(t *testing.T) {
	text := strings.Repeat("ã", messageLimit-20) + " <!here> fim"
	p := Event{"target": "UMARIA001", "person": "UMARIA001", "where": "Maria Teste", "as": "dono", "text": text}
	label, raw := nativeDetails(messageMethod, p)
	msg := approvalNotice(label, raw, strings.Repeat("pedido ", 60), 123456, 123456, 90)
	if n := len([]rune(msg)); n > 3000 {
		t.Fatal("Slack would refuse the approval", n)
	}
	for _, want := range []string{"EM SEU NOME", "notifica um grupo", "Para: <@UMARIA001>", text} {
		if !strings.Contains(msg, want) {
			t.Error("missing", want[:min(20, len(want))])
		}
	}
	if messageMention(p) != "Destino: <@UMARIA001>" || messageMention(Event{"target": "CGERAL0001"}) != "Destino: <#CGERAL0001>" || messageMention(Event{"target": "x> <!here"}) != "" {
		t.Fatal("mention")
	}
	if blocks := approvalBlocks(msg, messageMention(p), 9, true, true); len(blocks) != 3 || slackMap(blocks[1]["text"])["type"] != "mrkdwn" {
		t.Fatal(blocks)
	}
	if !messageTool(claudeTool, "mcp__"+messageServer+"__"+messageSend) || messageTool(claudeTool, "mcp__outro__"+messageSend) || messageTool(claudeTool, "mcp__"+messageServer+"__apagar") || messageTool(codexCommand, "mcp__"+messageServer+"__"+messageSend) {
		t.Fatal("tool match")
	}
}

func TestMessageFind(t *testing.T) {
	m, _, _ := messageFixture(t, modeRisk)
	m.api = func(_ context.Context, _, method string, p map[string]any) (Event, error) {
		if method != "users.list" {
			return nil, &slackProblem{Code: "missing_scope"}
		}
		if p["cursor"] == nil {
			return Event{"members": []any{Event{"id": "UJOAO00001", "real_name": "João Teste"}, Event{"id": "UANTIGO001", "real_name": "João Antigo", "deleted": true}}, "response_metadata": Event{"next_cursor": "b"}}, nil
		}
		return Event{"members": []any{Event{"id": "UJOAO00002", "real_name": "Joao Segundo"}}}, nil
	}
	out, err := m.find(context.Background(), "@joao")
	if err != nil || !strings.Contains(out, "UJOAO00001") || !strings.Contains(out, "UJOAO00002") || strings.Contains(out, "UANTIGO001") || !strings.Contains(out, "pesquisar canais") {
		t.Fatal(out, err)
	}
	if _, err = m.find(context.Background(), "@"); err == nil {
		t.Fatal("empty search")
	}
}

// The tool process, the queue and the controller working together.
func TestMessageRelay(t *testing.T) {
	m, calls, _ := messageFixture(t, modeAdmin)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go m.serve(ctx)
	in, feed := io.Pipe()
	answers, out := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- serveMessages(ctx, m.db, 5, false, in, out) }()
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
		return providerObject(v["result"])
	}
	if r := ask("initialize", Event{"protocolVersion": "2025-06-18"}); r["protocolVersion"] != "2025-06-18" {
		t.Fatal(r)
	}
	if r := ask("tools/list", nil); len(slackItems(r["tools"])) != 10 {
		t.Fatal(r)
	}
	r := ask("tools/call", Event{"name": messageSend, "arguments": Event{"destino": "CGERAL0001", "texto": "oi"}})
	if r["isError"] != false || !strings.Contains(fmt.Sprint(r["content"]), "enviada") || len(posts(*calls)) != 1 {
		t.Fatal(r)
	}
	feed.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// A finished execution cannot send, not even from a process left behind.
	if _, err := m.db.Exec("UPDATE job_runs SET finished=1 WHERE id=5"); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	line := jsonText(Event{"id": 1, "method": "tools/call", "params": Event{"name": messageSend, "arguments": Event{"destino": "CGERAL0001", "texto": "oi"}}}) + "\n"
	in2, feed2 := io.Pipe()
	go func() { _, _ = io.WriteString(feed2, line); time.Sleep(300 * time.Millisecond); feed2.Close() }()
	if err := serveMessages(ctx, m.db, 5, false, in2, &buf); err != nil || !strings.Contains(buf.String(), "já terminou") || len(posts(*calls)) != 1 {
		t.Fatal(buf.String(), err)
	}
}

func TestMessageToolWiring(t *testing.T) {
	yes := func(string, Event) bool { return true }
	base := ProviderRequest{Motor: "claude", Approve: yes, Messages: []string{"bin", "mcp", "/perfil", "5"}}
	if args := strings.Join(providerArgs(base), " "); !strings.Contains(args, `--mcp-config {"mcpServers":{"`+messageServer) {
		t.Fatal(args)
	}
	for _, r := range []ProviderRequest{{Motor: "claude", ReadOnly: true, Approve: yes, Messages: base.Messages}, {Motor: "claude", Investigation: true, Messages: base.Messages}} {
		if strings.Contains(strings.Join(providerArgs(r), " "), messageServer) {
			t.Error("read-only run received the message tool")
		}
	}
	for _, server := range []string{messageServer, "outro"} {
		p := fakeProvider(t, "codex")
		p.request.Messages = base.Messages
		p.hook = func(ev Event) {
			switch {
			case ev["method"] == "thread/start":
				servers := providerObject(providerObject(providerObject(ev["params"])["config"])["mcp_servers"])
				if providerObject(servers[messageServer])["command"] != "bin" {
					t.Error("codex config")
				}
			case ev["method"] == "turn/start":
				p.incoming <- Event{"id": 77, "method": "mcpServer/elicitation/request", "params": Event{"serverName": server}}
			case ev["id"] == 77 && ev["result"] != nil:
				p.finish("sol")
			}
		}
		if err := p.execute(); (err == nil) != (server == messageServer) {
			t.Error(server, err)
		}
	}
}

func TestHeld(t *testing.T) {
	h := &held{}
	if !h.while(func() bool { time.Sleep(20 * time.Millisecond); return h.sum() >= 15*time.Millisecond }) || h.sum() < 15*time.Millisecond {
		t.Fatal(h.sum())
	}
}

func TestMessageDelete(t *testing.T) {
	m, calls, asked := messageFixture(t, modeRisk)
	api := m.api
	m.api = func(ctx context.Context, identity, method string, p map[string]any) (Event, error) {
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
		return Event{"tool": messageDelete, "input": Event{"canal": canal, "ts": ts, "como": "dono"}}
	}
	for name, request := range map[string]Event{
		"pessoa": del("UMARIA001", "1700000000.000001"),
		"sem ts": del("CGERAL0001", ""),
		"ts":     del("CGERAL0001", "ontem"),
		"outra":  del("CGERAL0001", "1700000000.000009"),
	} {
		if out, err := m.handle(context.Background(), 1, request); err == nil || strings.Contains(err.Error(), "enviado") {
			t.Error(name, out, err)
		}
	}
	if len(posts(*calls)) != 0 || len(*asked) != 0 {
		t.Fatal(*calls)
	}
	// A grant for the whole request covers sending, never deleting.
	if _, err := m.db.Exec("INSERT INTO task_authorizations(job_id,proposal,scope,status,created,expires_at,actor,source,provider_run_id) VALUES(1,'{}',?,'consumed',1,2,'x',?,5)", nativeScope, runSource); err != nil || !runApproved(m.db, 5, messageMethod, Event{}) {
		t.Fatal(err)
	}
	out, err := m.handle(context.Background(), 1, del("CGERAL0001", "1700000000.000002"))
	if err != nil || !strings.Contains(out, "Mensagem apagada") {
		t.Fatal(out, err)
	}
	sent := posts(*calls)
	if len(sent) != 1 || sent[0].identity != "bot_token" || sent[0].method != "chat.delete" || sent[0].params["ts"] != "1700000000.000002" || len(sent[0].params) != 2 {
		t.Fatal(sent)
	}
	if len(*asked) != 1 || !(*asked)[0].has("delete") || (*asked)[0].str("as") != "bot" || (*asked)[0].str("text") != "aviso <!here> antigo" {
		t.Fatal(*asked)
	}
	label, body := messageNotice((*asked)[0])
	if label != "APAGAR mensagem · como bot" || !strings.Contains(body, "Para: #geral (CGERAL0001)\nMensagem: 1700000000.000002\n\naviso") {
		t.Fatal(label, body)
	}
	if l, raw := nativeDetails(messageMethod, (*asked)[0]); l != label || raw == "" {
		t.Fatal(l, raw)
	}
	m.approve = func(Event) bool { return false }
	if _, err := m.handle(context.Background(), 1, del("CGERAL0001", "1700000000.000003")); err == nil || !strings.Contains(err.Error(), "Nada foi apagado") || len(posts(*calls)) != 1 {
		t.Fatal(err, posts(*calls))
	}
	m.approve = func(Event) bool { return true }
	m.api = func(_ context.Context, _, method string, p map[string]any) (Event, error) {
		switch method {
		case "conversations.replies":
			return Event{"messages": []any{map[string]any{"ts": p["ts"], "text": "x"}}}, nil
		case "chat.delete":
			return nil, &slackProblem{Code: "cant_delete_message"}
		}
		return Event{"channel": Event{"name": "geral"}}, nil
	}
	if _, err := m.handle(context.Background(), 1, del("CGERAL0001", "1700000000.000004")); err == nil || !strings.Contains(err.Error(), "do próprio bot. Nada foi apagado") {
		t.Fatal(err)
	}
	if !messageTool(claudeTool, "mcp__"+messageServer+"__"+messageDelete) {
		t.Fatal("tool not recognized")
	}
}

func TestMessageFile(t *testing.T) {
	var stored []byte
	base := fileServer(t, func(w http.ResponseWriter, r *http.Request) { stored, _ = io.ReadAll(r.Body) })
	m, calls, asked := messageFixture(t, modeRisk)
	m.root = t.TempDir()
	_, out := jobFiles(m.root, 1)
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
	inner := m.api
	m.api = func(ctx context.Context, identity, method string, p map[string]any) (Event, error) {
		if method == "files.getUploadURLExternal" {
			*calls = append(*calls, sentCall{identity, method, Event(p)})
			return Event{"ok": true, "file_id": "F1", "upload_url": base + "/up"}, nil
		}
		return inner(ctx, identity, method, p)
	}
	// A run-wide grant covers text, never a file.
	if _, err := m.db.Exec("INSERT INTO task_authorizations(job_id,proposal,scope,status,created,expires_at,actor,source,provider_run_id) VALUES(1,'{}',?,'consumed',1,2,'x',?,5)", nativeScope, runSource); err != nil {
		t.Fatal(err)
	}
	res, err := m.handle(context.Background(), 7, sendRequest(Event{"destino": "UMARIA001", "texto": "segue", "arquivo": "plano.html", "thread_ts": "1700000000.000009"}))
	if err != nil || !strings.Contains(res, "plano.html anexado") || len(*asked) != 1 || string(stored) != "<html>plano</html>" {
		t.Fatal(res, err, len(*asked), string(stored))
	}
	if _, body := messageNotice((*asked)[0]); !strings.Contains(body, "Anexo: plano.html (1 KB)") {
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
		if res, err := m.handle(context.Background(), 8, sendRequest(in)); err == nil || !strings.Contains(err.Error(), "Nada foi enviado") {
			t.Error(name, res, err)
		}
	}
	if _, err := m.handle(context.Background(), 8, Event{"tool": messageEdit, "input": Event{"canal": "CGERAL0001", "ts": "1700000000.000001", "texto": "novo", "arquivo": "plano.html"}}); err == nil {
		t.Error("edit with file")
	}
	if len(posts(*calls)) != 0 || len(*asked) != 0 {
		t.Fatal(*calls)
	}
	// Changed after the approval: nothing leaves.
	m.approve = func(Event) bool { write("plano.html", "<html>outro</html>"); return true }
	if _, err := m.handle(context.Background(), 9, sendRequest(Event{"destino": "UMARIA001", "texto": "oi", "arquivo": "plano.html"})); err == nil || !strings.Contains(err.Error(), "mudou") || len(posts(*calls)) != 0 {
		t.Fatal(err, *calls)
	}
	// The message left and Slack refused the file: say both.
	m.approve = func(Event) bool { return true }
	m.api = func(ctx context.Context, identity, method string, p map[string]any) (Event, error) {
		switch method {
		case "files.getUploadURLExternal":
			return Event{"ok": true, "file_id": "F1", "upload_url": base + "/up"}, nil
		case "files.completeUploadExternal":
			return nil, &slackProblem{Code: "not_in_channel"}
		}
		return inner(ctx, identity, method, p)
	}
	if _, err := m.handle(context.Background(), 10, sendRequest(Event{"destino": "CGERAL0001", "texto": "oi", "arquivo": "plano.html"})); err == nil || !strings.Contains(err.Error(), "Mensagem enviada") || !strings.Contains(err.Error(), "não foi") || strings.Contains(err.Error(), "Nada foi enviado") {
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
		args := messageCommand(bin, root, 5, only)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		cmd := exec.CommandContext(ctx, args[0], args[1:]...)
		cmd.Stdin = strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}` + "\n")
		out, err := cmd.Output()
		cancel()
		if err != nil {
			t.Fatal(only, err)
		}
		tools := slackItems(obj(panelDecode(string(out))["result"])["tools"])
		names := jsonText(tools)
		if len(tools) != want || strings.Contains(names, `"`+messageSend+`"`) == only || strings.Contains(names, `"`+reminderSet+`"`) == only {
			t.Fatal(only, len(tools), names)
		}
	}
}
