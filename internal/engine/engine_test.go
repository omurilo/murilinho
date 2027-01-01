package engine

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"murilinho/internal/base"
)

// shown stands for the notice of the controller. It refuses a command that is
// too long, and shows a part of a long file.
func shown(_ string, p Event) bool {
	return Askable(p) && (p.Str("tool_name") != "Bash" || len(base.JSON(p)) < 20000)
}

type mockEngine struct {
	*stream
	incoming chan Event
	acks     []string
	observed []Event
	sent     []Event
	hook     func(Event)
}

func fakeEngine(t *testing.T, motor string) *mockEngine {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	t.Cleanup(cancel)
	events := make(chan Event, 64)
	p := &mockEngine{stream: &stream{events: events, ctx: ctx, request: Request{Motor: motor, Model: "sol", Prompt: "test", Root: "/tmp", Shown: shown, ReadAgents: []string{"revisor", "planejador"}}}, incoming: events}
	p.request.Observe = func(ev Event) error { p.observed = append(p.observed, ev); return nil }
	p.request.Ack = func(id, state string) error { p.acks = append(p.acks, id+" "+state); return nil }
	p.write = func(ev Event) error {
		p.sent = append(p.sent, ev)
		switch ev.Str("method") {
		case "initialize":
			p.reply(ev, Event{})
		case "thread/start", "thread/resume":
			p.reply(ev, Event{"thread": Event{"id": "existing"}})
		case "turn/start":
			p.reply(ev, Event{"turn": Event{"id": base.Map(ev["params"]).Str("model")}})
		}
		if p.hook != nil {
			p.hook(ev)
		}
		return nil
	}
	return p
}
func (p *mockEngine) reply(ev Event, result Event) {
	p.incoming <- Event{"id": ev["id"], "result": result}
}
func (p *mockEngine) notify(m string, params Event) {
	p.incoming <- Event{"method": m, "params": params}
}
func (p *mockEngine) finish(turn string) {
	p.notify("item/completed", Event{"turnId": turn, "item": Event{"type": "agentMessage", "phase": "final_answer", "text": "answer " + turn}})
	p.notify("item/completed", Event{"turnId": turn, "item": Event{"type": "agentMessage", "phase": "commentary", "text": "not final"}})
	p.notify("turn/completed", Event{"turn": Event{"id": turn, "status": "completed"}})
}
func TestProviderResumeAndSteer(t *testing.T) {
	p := fakeEngine(t, "codex")
	p.request.Session = "existing"
	p.request.Controls = func() []Event { return []Event{{"id": "c", "text": "change", "model": "astra"}} }
	p.hook = func(ev Event) {
		params := base.Map(ev["params"])
		switch ev.Str("method") {
		case "thread/start":
			t.Fatal("restarted session")
		case "thread/resume":
			if params["threadId"] != "existing" || params["approvalPolicy"] != "on-request" || params["approvalsReviewer"] != "auto_review" {
				t.Fatal(params)
			}
		case "turn/start":
			model := params.Str("model")
			if model == "sol" {
				p.notify("item/started", Event{"item": Event{"type": "commandExecution", "command": "pwd", "exitCode": 0}})
			} else {
				if model != "astra" || params["threadId"] != "existing" || !reflect.DeepEqual(p.acks, []string{"c sent", "c accepted"}) {
					t.Fatal(params, p.acks)
				}
				for _, pair := range [][2]int{{110, 10}, {110, 10}, {125, 15}} {
					p.notify("thread/tokenUsage/updated", Event{"turnId": "astra", "tokenUsage": Event{"total": Event{"inputTokens": pair[0]}, "last": Event{"inputTokens": pair[1]}}})
				}
				p.finish("astra")
			}
		case "turn/steer":
			if params["expectedTurnId"] != "sol" || !reflect.DeepEqual(p.acks, []string{"c sent"}) {
				t.Fatal(params, p.acks)
			}
			p.finish("sol") // completion can arrive before the RPC response
			p.reply(ev, Event{"turnId": "sol"})
		}
	}
	if err := p.execute(); err != nil {
		t.Fatal(err)
	}
	if p.answer != "answer astra" || p.usage["input_tokens"] != 25 || !reflect.DeepEqual(p.acks, []string{"c sent", "c accepted", "c answered"}) {
		t.Fatal(p.answer, p.usage, p.acks)
	}
	if !strings.Contains(lowerJSON(p.observed), "command_execution") {
		t.Fatal("missing normalized event")
	}
}
func TestProviderSteerLost(t *testing.T) {
	p := fakeEngine(t, "codex")
	p.request.Controls = func() []Event { return []Event{{"id": "c", "text": "change"}} }
	p.hook = func(ev Event) {
		switch ev.Str("method") {
		case "turn/start":
			p.notify("turn/started", Event{})
		case "turn/steer":
			close(p.incoming)
		}
	}
	if err := p.execute(); err == nil || !reflect.DeepEqual(p.acks, []string{"c sent", "c uncertain"}) {
		t.Fatal(err, p.acks)
	}
}
func TestProviderApprovals(t *testing.T) {
	for _, mode := range []string{"readonly", "unknown", "panic", "normal"} {
		t.Run(mode, func(t *testing.T) {
			p := fakeEngine(t, "codex")
			p.request.ReadOnly = mode == "readonly"
			method := "item/commandExecution/requestApproval"
			if mode == "unknown" {
				method = "other/requestApproval"
			}
			calls := 0
			p.request.Approve = func(m string, params Event) bool {
				calls++
				if mode == "panic" {
					panic("private")
				}
				return calls == 1
			}
			p.hook = func(ev Event) {
				if ev.Str("method") == "thread/start" && mode == "readonly" && base.Map(ev["params"])["sandbox"] != "read-only" {
					t.Fatal("missing sandbox")
				}
				if ev.Str("method") == "turn/start" {
					p.incoming <- Event{"method": method, "id": 80, "params": Event{"itemId": "1"}}
				}
				if ev["id"] == 80 && mode == "normal" {
					if base.Map(ev["result"])["decision"] != "accept" {
						t.Fatal(ev)
					}
					p.incoming <- Event{"method": method, "id": 81, "params": Event{"itemId": "2"}}
				}
			}
			if err := p.execute(); err == nil || err.Error() != "approval_required" {
				t.Fatal(err)
			}
			last := p.sent[len(p.sent)-1]
			if mode == "unknown" {
				if last["error"] == nil {
					t.Fatal(last)
				}
			} else if base.Map(last["result"])["decision"] != "decline" {
				t.Fatal(last)
			}
			if calls != map[string]int{"normal": 2, "panic": 1}[mode] {
				t.Fatal(calls)
			}
		})
	}
}
func TestProviderSanitizedError(t *testing.T) {
	for marker, expected := range map[string]string{"already has an active writer": "thread_busy", "usage_limit_exceeded": "quota", "thread not found": "missing_thread", "contextWindowExceeded": "context_limit", "failed to resume": "invalid_resume", "permission denied": "permission_denied", "model_not_found": "model_unavailable"} {
		p := fakeEngine(t, "codex")
		p.request.Session = "existing"
		reset := time.Now().Unix() + 300
		p.write = func(ev Event) error {
			switch ev["method"] {
			case "initialize":
				p.reply(ev, Event{})
			case "initialized":
			case "thread/resume":
				p.incoming <- Event{"id": ev["id"], "error": Event{"code": -32600, "message": "private " + marker, "resetsAt": float64(reset)}}
			default:
				t.Fatal("unexpected retry", ev)
			}
			return nil
		}
		err := p.execute()
		var pe *Error
		if !errors.As(err, &pe) || pe.Reason != expected || pe.Operation != "thread/resume" || pe.RPCCode != -32600 || strings.Contains(lowerJSON(p.observed), "private") {
			t.Fatal(marker, err, p.observed)
		}
		if expected == "quota" && int64(pe.ResetAt) != reset {
			t.Fatal("missing reset")
		}
	}
}
func TestProviderClaude(t *testing.T) {
	p := fakeEngine(t, "claude")
	var first string
	p.request.Controls = func() []Event { return []Event{{"id": "followup", "text": "continue"}} }
	p.hook = func(ev Event) {
		if ev["priority"] != "next" {
			t.Fatal("missing priority")
		}
		if first == "" {
			first = ev.Str("uuid")
			p.incoming <- Event{"type": "system", "subtype": "init", "session_id": "existing"}
			return
		}
		p.incoming <- Event{"type": "user", "uuid": "followup", "isReplay": true}
		p.incoming <- Event{"type": "assistant", "message": Event{"content": []any{Event{"type": "thinking", "thinking": "private"}, Event{"type": "text", "text": "visible"}}}}
		for _, id := range []string{first, "followup"} {
			p.incoming <- Event{"type": "result", "subtype": "success", "user_message_uuid": id, "result": id, "usage": Event{"input_tokens": 10, "cache_read_input_tokens": 3}}
		}
	}
	if err := p.execute(); err != nil {
		t.Fatal(err)
	}
	if p.answer != "followup" || p.session != "existing" || p.usage["cached_input_tokens"] != 6 || strings.Contains(lowerJSON(p.observed), "private") || !reflect.DeepEqual(p.acks, []string{"followup sent", "followup accepted", "followup answered"}) {
		t.Fatal(p.acks, p.answer, p.session, p.usage)
	}
}

// Resuming a session whose background agents died: the CLI answers its own
// notice first, with an empty result.
func TestProviderClaudeOwnTurn(t *testing.T) {
	p := fakeEngine(t, "claude")
	p.hook = func(ev Event) {
		p.incoming <- Event{"type": "system", "subtype": "init", "session_id": "existing"}
		p.incoming <- Event{"type": "result", "subtype": "success", "result": "", "num_turns": 0, "origin": Event{"kind": "task-notification"}}
		p.incoming <- Event{"type": "result", "subtype": "success", "result": "pronto", "user_message_uuid": ev["uuid"]}
	}
	if err := p.execute(); err != nil || p.answer != "pronto" {
		t.Fatal(err, p.answer)
	}
}

// The first answer comes with two subagents at work. The request must wait for
// both, and send the answer that closes the last turn.
func TestProviderClaudeWaitsForAgents(t *testing.T) {
	defer func(d time.Duration) { agentNotice = d }(agentNotice)
	agentNotice = 300 * time.Millisecond
	tasks := func(kinds ...string) Event {
		list := []any{}
		for _, k := range kinds {
			list = append(list, Event{"task_type": k})
		}
		return Event{"type": "system", "subtype": "background_tasks_changed", "tasks": list}
	}
	start := Event{"type": "system", "subtype": "init", "session_id": "existing"}
	own := func(text string) Event {
		return Event{"type": "result", "subtype": "success", "result": text, "origin": Event{"kind": "task-notification"}, "usage": Event{"input_tokens": 1}}
	}
	for name, c := range map[string]struct {
		before, after []Event
		want          string
		input         int
	}{
		"waits for both":              {[]Event{tasks("local_agent", "local_agent", "local_bash")}, []Event{tasks("local_agent", "local_bash"), start, own("um pronto"), tasks("local_bash"), start, own("os dois prontos")}, "os dois prontos", 3},
		"empty notice keeps answer":   {[]Event{tasks("local_agent")}, []Event{tasks(), start, own("")}, "iniciado", 2},
		"finished inside the turn":    {[]Event{tasks("local_agent"), tasks()}, nil, "iniciado", 1},
		"shell alone holds nothing":   {[]Event{tasks("local_bash")}, nil, "iniciado", 1},
		"agent started by the notice": {[]Event{tasks("local_agent")}, []Event{tasks(), start, tasks("local_agent"), own("mais um"), tasks(), start, own("fim")}, "fim", 3},
	} {
		t.Run(name, func(t *testing.T) {
			p := fakeEngine(t, "claude")
			p.hook = func(ev Event) {
				p.incoming <- start
				for _, e := range c.before {
					p.incoming <- e
				}
				p.incoming <- Event{"type": "result", "subtype": "success", "result": "iniciado", "user_message_uuid": ev["uuid"], "usage": Event{"input_tokens": 1}}
				go func() {
					time.Sleep(150 * time.Millisecond)
					for _, e := range c.after {
						p.incoming <- e
						time.Sleep(20 * time.Millisecond)
					}
				}()
			}
			if err := p.execute(); err != nil || p.answer != c.want || p.usage["input_tokens"] != c.input {
				t.Fatal(err, p.answer, p.usage)
			}
		})
	}
}

// A failure after the first answer still reaches the owner as a failure.
func TestProviderClaudeAgentTurnFails(t *testing.T) {
	p := fakeEngine(t, "claude")
	p.hook = func(ev Event) {
		p.incoming <- Event{"type": "system", "subtype": "init", "session_id": "existing"}
		p.incoming <- Event{"type": "system", "subtype": "background_tasks_changed", "tasks": []any{Event{"task_type": "local_agent"}}}
		p.incoming <- Event{"type": "result", "subtype": "success", "result": "iniciado", "user_message_uuid": ev["uuid"]}
		p.incoming <- Event{"type": "result", "subtype": "error", "is_error": true, "result": "You've hit your usage limit", "origin": Event{"kind": "task-notification"}}
	}
	if err := p.execute(); err == nil || err.Error() != "quota" {
		t.Fatal(err)
	}
}
func TestProviderClaudeNoCorrelation(t *testing.T) {
	p := fakeEngine(t, "claude")
	p.request.Controls = func() []Event { return []Event{{"id": "followup", "text": "continue"}} }
	p.hook = func(ev Event) {
		if ev["uuid"] == "followup" {
			p.incoming <- Event{"type": "result", "subtype": "success", "result": "unconfirmed"}
		} else {
			p.incoming <- Event{"type": "system", "subtype": "init", "session_id": "existing"}
		}
	}
	if err := p.execute(); err == nil || err.Error() != "uncorrelated_result" || !reflect.DeepEqual(p.acks, []string{"followup sent", "followup uncertain"}) {
		t.Fatal(err, p.acks)
	}
}
