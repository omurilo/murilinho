package engine

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"murilinho/internal/base"
)

func TestClaudeNativeFlow(t *testing.T) {
	for _, mode := range []string{"allow", "deny", "readonly", "sensitive", "unknown", "panic", "malformed"} {
		t.Run(mode, func(t *testing.T) {
			p := fakeEngine(t, "claude")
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
				if m != ClaudeTool || !reflect.DeepEqual(v["input"], input) {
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
			if (calls == 1) != base.In(mode, "allow", "deny", "panic", "sensitive") {
				t.Fatal("unexpected approval")
			}
		})
	}
}

func TestCodexFilePrompt(t *testing.T) {
	p := fakeEngine(t, "codex")
	p.request.Approve = func(method string, r Event) bool {
		return method == CodexFile && len(base.Items(r["changes"])) == 1
	}
	p.hook = func(ev Event) {
		if ev["method"] == "turn/start" {
			p.notify("item/started", Event{"turnId": "sol", "threadId": "existing", "item": Event{"id": "change", "type": "fileChange", "changes": []any{Event{"path": "example.txt", "diff": "+sample"}}}})
			p.incoming <- Event{"id": 81, "method": CodexFile, "params": Event{"threadId": "existing", "turnId": "sol", "itemId": "change"}}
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
	c := codexTransport{stream: p.stream, turn: "sol"}
	for _, params := range []Event{{"turnId": "wrong"}, {"threadId": "wrong"}, {"availableDecisions": []any{"acceptForSession", "decline"}}} {
		if c.matchesApproval(CodexCommand, params) {
			t.Fatal("scope mismatch")
		}
	}
	if c.matchesApproval(CodexFile, Event{"grantRoot": "/tmp"}) {
		t.Fatal("unexpected directory permission")
	}
}

func TestPermissionProvider(t *testing.T) {
	run := func(readonly bool, name string, input Event, auto, human bool) (*mockEngine, int, error) {
		p := fakeEngine(t, "claude")
		calls := 0
		p.request.ReadOnly = readonly
		p.request.Auto = func(string, Event) bool { return auto }
		p.request.Approve = func(string, Event) bool { calls++; return human }
		p.incoming <- Event{"type": "control_request", "request_id": "r", "request": Event{"subtype": ClaudeTool, "tool_use_id": "t", "tool_name": name, "input": input}}
		p.incoming <- Event{"type": "result", "session_id": "s", "subtype": "success", "result": "fim", "permission_denials": []any{}}
		err := p.execute()
		return p, calls, err
	}
	behavior := func(p *mockEngine) string {
		return base.Map(base.Map(p.sent[1]["response"])["response"]).Str("behavior")
	}
	if p, calls, err := run(false, "mcp__x__send", Event{}, true, false); err != nil || calls != 0 || behavior(p) != "allow" {
		t.Fatal("auto", err)
	}
	if p, calls, err := run(true, "Bash", Event{"command": "ls"}, true, true); err == nil || calls != 0 || behavior(p) != "deny" {
		t.Fatal("read-only run escaped its limits")
	}
	if p, calls, err := run(false, "mcp__x__send", Event{"text": "oi"}, false, true); err != nil || calls != 1 || behavior(p) != "allow" {
		t.Fatal("any tool must reach the owner", err)
	}
	if _, calls, err := run(false, "Write", Event{"file_path": "/x", "content": strings.Repeat("linha\n", 9000)}, false, false); err == nil || calls != 1 {
		t.Fatal("human denial must stop")
	}
	if p, calls, err := run(false, "Bash", Event{"command": strings.Repeat("echo a;", 9000)}, false, true); err != nil || calls != 0 || behavior(p) != "deny" || p.answer != "fim" {
		t.Fatal("undisplayable action must be refused without ending the turn", err)
	}
	args := strings.Join(arguments(Request{Motor: "claude", Approve: func(string, Event) bool { return false }}), " ")
	if !strings.Contains(args, "--permission-prompt-tool stdio") || !strings.Contains(args, `"ask":["Bash"`) || strings.Contains(args, "bypass") {
		t.Fatal(args)
	}
}

func TestComputerDenialSource(t *testing.T) {
	for _, c := range []struct {
		tool   string
		failed bool
		stop   bool
	}{{"Bash", false, false}, {"Bash", true, false}, {"Read", false, false}, {"mcp__slack__slack_read_thread", false, false}, {"mcp__computer-use__screenshot", false, true}, {"mcp__desktop__click", true, true}} {
		p := fakeEngine(t, "claude")
		p.incoming <- Event{"type": "assistant", "message": Event{"content": []any{Event{"type": "tool_use", "id": "t", "name": c.tool, "input": Event{}}}}}
		p.incoming <- Event{"type": "user", "message": Event{"content": []any{Event{"type": "tool_result", "tool_use_id": "t", "is_error": c.failed, "content": "Computer Use was not approved"}}}}
		p.incoming <- Event{"type": "result", "session_id": "s", "subtype": "success", "result": "fim"}
		if err := p.execute(); (err != nil) != c.stop {
			t.Error(c, err)
		}
	}
}

func TestMessageToolWiring(t *testing.T) {
	yes := func(string, Event) bool { return true }
	req := Request{Motor: "claude", Approve: yes, Messages: []string{"bin", "mcp", "/perfil", "5"}}
	if args := strings.Join(arguments(req), " "); !strings.Contains(args, `--mcp-config {"mcpServers":{"`+MessageServer) {
		t.Fatal(args)
	}
	for _, r := range []Request{{Motor: "claude", ReadOnly: true, Approve: yes, Messages: req.Messages}, {Motor: "claude", Investigation: true, Messages: req.Messages}} {
		if strings.Contains(strings.Join(arguments(r), " "), MessageServer) {
			t.Error("read-only run received the message tool")
		}
	}
	for _, server := range []string{MessageServer, "outro"} {
		p := fakeEngine(t, "codex")
		p.request.Messages = req.Messages
		p.hook = func(ev Event) {
			switch {
			case ev["method"] == "thread/start":
				servers := base.Map(base.Map(base.Map(ev["params"])["config"])["mcp_servers"])
				if base.Map(servers[MessageServer])["command"] != "bin" {
					t.Error("codex config")
				}
			case ev["method"] == "turn/start":
				p.incoming <- Event{"id": 77, "method": "mcpServer/elicitation/request", "params": Event{"serverName": server}}
			case ev["id"] == 77 && ev["result"] != nil:
				p.finish("sol")
			}
		}
		if err := p.execute(); (err == nil) != (server == MessageServer) {
			t.Error(server, err)
		}
	}
}

func TestClaudeLapsedReply(t *testing.T) {
	for _, lapsed := range []bool{true, false} {
		var sent Event
		s := &stream{ctx: context.Background(), request: Request{Root: "/tmp", Shown: shown, Approve: func(string, Event) bool { return false }, Denied: func() string { return map[bool]string{true: "O prazo venceu e o dono não negou."}[lapsed] }}, write: func(e Event) error { sent = e; return nil }}
		err := s.claudeApproval(Event{"request_id": "r", "request": Event{"subtype": ClaudeTool, "tool_name": "Bash", "tool_use_id": "a", "input": Event{"command": "touch x"}}})
		if err == nil || strings.Contains(base.JSON(sent), "não negou") != lapsed {
			t.Fatal(lapsed, err, base.JSON(sent))
		}
	}
}
