package app

import (
	"murilinho/internal/base"
	"os"
	"strings"
	"testing"
)

// child plays a subagent the way the app-server reports it.
func (p *mockProvider) child(id, step string) {
	p.notify("item/started", Event{"threadId": "existing", "turnId": "sol", "item": Event{"type": "subAgentActivity", "id": step, "kind": "started", "agentThreadId": id}})
	p.notify("turn/started", Event{"threadId": id, "turn": Event{"id": "t-" + id}})
}
func (p *mockProvider) asks(id any, method, thread, item string) {
	p.incoming <- Event{"id": id, "method": method, "params": Event{"threadId": thread, "turnId": "t-" + thread, "itemId": item, "command": "go test", "cwd": "/tmp"}}
}
func (p *mockProvider) roles(ev Event, roles map[string]string) {
	if ev.str("method") == "thread/read" {
		p.reply(ev, Event{"thread": Event{"agentRole": roles[providerObject(ev["params"]).str("threadId")]}})
	}
}
func (p *mockProvider) decision(id any) string {
	for _, ev := range p.sent {
		if ev["id"] == id && ev["result"] != nil {
			return providerObject(ev["result"]).str("decision")
		}
	}
	return ""
}

func TestCodexAgentsConfig(t *testing.T) {
	p := fakeProvider(t, "codex")
	p.request.Agents, p.request.Subagents, p.request.Messages = specialistAgents("sol", "astra"), "luna", []string{"murilinho", "mcp"}
	var file string
	p.hook = func(ev Event) {
		switch ev.str("method") {
		case "thread/start":
			config := providerObject(providerObject(ev["params"])["config"])
			agents := providerObject(config["agents"])
			file = providerObject(agents[reviewAgent]).str("config_file")
			b, err := os.ReadFile(file)
			if err != nil || agents["default_subagent_model"] != "luna" || agents[plannerAgent] == nil || config["mcp_servers"] == nil || !strings.Contains(string(b), `model = "astra"`) || !strings.Contains(string(b), "developer_instructions = \"Você revisa") {
				t.Error(config, string(b), err)
			}
		case "turn/start":
			p.finish("sol")
		}
	}
	if err := p.execute(); err != nil {
		t.Fatal(err)
	}
	if base.Exists(file) {
		t.Fatal("left the definitions behind")
	}
	// A consultation does not get agents that could act.
	q := fakeProvider(t, "codex")
	q.request.Agents, q.request.Subagents, q.request.ReadOnly = "{}", "luna", true
	q.hook = func(ev Event) {
		if ev.str("method") == "thread/start" && providerObject(ev["params"])["config"] != nil {
			t.Error("agents in a consultation")
		}
		if ev.str("method") == "turn/start" {
			q.finish("sol")
		}
	}
	if err := q.execute(); err != nil {
		t.Fatal(err)
	}
}

// What a subagent asks goes through the same decision, and the reviewer never
// changes files.
func TestCodexAgentsApprovals(t *testing.T) {
	p := fakeProvider(t, "codex")
	var asked, refusals []string
	p.request.Approve = func(method string, in Event) bool { asked = append(asked, method); return true }
	p.request.Refuse = func(_ string, in Event) string {
		refusals = append(refusals, in.str("tool_name")+" "+providerObject(in["input"]).str("subagent_type")+providerObject(in["input"]).str("file_path"))
		if strings.HasSuffix(providerObject(in["input"]).str("file_path"), "projeto.go") {
			return "só lê"
		}
		return ""
	}
	file := func(thread, item, path string) {
		p.notify("item/started", Event{"threadId": thread, "turnId": "t-" + thread, "item": Event{"type": "fileChange", "id": item, "changes": []any{Event{"path": path}}}})
	}
	p.hook = func(ev Event) {
		p.roles(ev, map[string]string{"filho": "worker", "rev": reviewAgent})
		switch ev.str("method") {
		case "turn/start":
			p.child("filho", "passo1")
			p.child("rev", "passo2")
			p.asks("a1", codexCommand, "filho", "")
			file("filho", "f1", "/tmp/a.txt")
			p.asks("a2", codexFile, "filho", "f1")
			file("filho", "f2", "projeto.go")
			p.asks("a3", codexFile, "filho", "f2")
			file("rev", "f3", "/tmp/b.txt")
			p.asks("a4", codexFile, "rev", "f3")
			p.notify("turn/completed", Event{"threadId": "filho", "turn": Event{"id": "t-filho", "status": "completed"}})
			p.notify("turn/completed", Event{"threadId": "rev", "turn": Event{"id": "t-rev", "status": "completed"}})
			p.finish("sol")
		case "turn/steer":
			p.reply(ev, Event{})
		}
	}
	if err := p.execute(); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{"a1": "accept", "a2": "accept", "a3": "decline", "a4": "decline"} {
		if got := p.decision(id); got != want {
			t.Fatal(id, got)
		}
	}
	if len(asked) != 2 || !panelIn("Agent "+reviewAgent, refusals...) || !panelIn("Edit /tmp/projeto.go", refusals...) {
		t.Fatal(asked, refusals)
	}
	if all := providerJSON(p.sent); !strings.Contains(all, "só lê") || !strings.Contains(providerJSON(p.observed), "subagente "+reviewAgent) {
		t.Fatal(all)
	}
}

// A thread that this request did not open has no say.
func TestCodexStrangerApproval(t *testing.T) {
	p := fakeProvider(t, "codex")
	p.request.Approve = func(string, Event) bool { t.Error("asked"); return true }
	p.hook = func(ev Event) {
		if ev.str("method") == "turn/start" {
			p.notify("turn/started", Event{"threadId": "outra", "turn": Event{"id": "t-outra"}})
			p.asks("x", codexCommand, "outra", "")
		}
	}
	if err := p.execute(); err == nil || err.Error() != "approval_required" || p.decision("x") != "decline" {
		t.Fatal(err)
	}
}

// The engine answers while a subagent works: the request waits, opens another
// turn and publishes only the last answer. The consumption of both counts.
func TestCodexWaitsForAgents(t *testing.T) {
	p := fakeProvider(t, "codex")
	used := func(thread, turn string, total, last int) {
		p.notify("thread/tokenUsage/updated", Event{"threadId": thread, "turnId": turn, "tokenUsage": Event{"total": Event{"inputTokens": total}, "last": Event{"inputTokens": last}}})
	}
	turns := 0
	p.hook = func(ev Event) {
		p.roles(ev, nil)
		if ev.str("method") != "turn/start" {
			return
		}
		turns++
		if turns == 1 {
			p.child("filho", "passo1")
			used("existing", "sol", 110, 10)
			p.finish("sol")
			p.notify("item/completed", Event{"threadId": "filho", "turnId": "t-filho", "item": Event{"type": "agentMessage", "phase": "final_answer", "text": "do filho"}})
			used("filho", "t-filho", 40, 40)
			p.notify("turn/completed", Event{"threadId": "filho", "turn": Event{"id": "t-filho", "status": "completed"}})
			return
		}
		if !strings.Contains(providerJSON(ev["params"]), "subagentes") {
			t.Error(ev)
		}
		p.notify("item/completed", Event{"turnId": "sol", "item": Event{"type": "agentMessage", "phase": "final_answer", "text": "reunida"}})
		p.notify("turn/completed", Event{"turn": Event{"id": "sol", "status": "completed"}})
	}
	if err := p.execute(); err != nil {
		t.Fatal(err)
	}
	if turns != 2 || p.answer != "reunida" || p.usage["input_tokens"] != 50 {
		t.Fatal(turns, p.answer, p.usage)
	}
}

// Older models report subagents as calls of the parent.
func TestCodexEarlierAgents(t *testing.T) {
	p := fakeProvider(t, "codex")
	p.request.Approve = func(string, Event) bool { return true }
	p.hook = func(ev Event) {
		p.roles(ev, nil)
		if ev.str("method") == "turn/start" {
			call := func(tool, status string) {
				p.notify("item/completed", Event{"threadId": "existing", "turnId": "sol", "item": Event{"type": "collabAgentToolCall", "id": tool, "tool": tool, "receiverThreadIds": []any{"filho"}, "agentsStates": Event{"filho": Event{"status": status}}}})
			}
			call("spawnAgent", "running")
			p.notify("turn/started", Event{"threadId": "filho", "turn": Event{"id": "t-filho"}})
			p.asks("a", codexCommand, "filho", "")
			call("wait", "completed")
			p.finish("sol")
		}
	}
	if err := p.execute(); err != nil || p.decision("a") != "accept" || p.answer != "answer sol" {
		t.Fatal(err, p.answer)
	}
}
