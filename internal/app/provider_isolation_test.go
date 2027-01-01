package app

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"

	"murilinho/internal/base"
)

func TestProviderCodexInvestigation(t *testing.T) {
	for _, confirmed := range []bool{true, false} {
		p := fakeProvider(t, "codex")
		p.request.Investigation = true
		p.request.Controls = func() []Event { t.Fatal("background read consumed control"); return nil }
		sent := false
		p.write = func(ev Event) error {
			params := base.Map(ev["params"])
			switch ev["method"] {
			case "initialize":
				p.reply(ev, Event{})
			case "initialized":
			case "thread/start":
				if !reflect.DeepEqual(params["dynamicTools"], []Event{}) || !reflect.DeepEqual(params["environments"], []Event{}) || params["isolatedDynamicTools"] != true || params["ephemeral"] != true || params["sandbox"] != "read-only" || params["approvalPolicy"] != "never" {
					t.Fatal(params)
				}
				p.reply(ev, Event{"thread": Event{"id": "transient", "ephemeral": true}, "isolatedDynamicTools": confirmed, "approvalPolicy": "never", "sandbox": Event{"type": "readOnly", "networkAccess": false}})
			case "turn/start":
				sent = true
				p.reply(ev, Event{"turn": Event{"id": "sol"}})
				p.finish("sol")
			default:
				t.Fatal("unexpected method", ev)
			}
			return nil
		}
		err := p.execute()
		if (err == nil) != confirmed || sent != confirmed {
			t.Fatal(confirmed, sent, err)
		}
		for _, ev := range p.observed {
			if ev["type"] == "thread.started" {
				t.Fatal("temporary session cannot overwrite original")
			}
		}
	}
}

func TestProviderClaudeInvestigation(t *testing.T) {
	for _, tools := range [][]any{{}, {"mcp__calendar__write"}} {
		p := fakeProvider(t, "claude")
		p.request.Investigation = true
		args := providerArgs(p.request)
		idx := slices.Index(args, "--tools")
		if idx < 0 || args[idx+1] != "" || !slices.Contains(args, "--strict-mcp-config") || !slices.Contains(args, "--disable-slash-commands") || !slices.Contains(args, "--no-session-persistence") || !slices.Contains(args, "dontAsk") {
			t.Fatal(args)
		}
		p.hook = func(ev Event) {
			p.incoming <- Event{"type": "system", "subtype": "init", "tools": tools, "session_id": "temporary"}
			p.incoming <- Event{"type": "result", "subtype": "success", "result": "analysis"}
		}
		if err := p.execute(); (err == nil) != (len(tools) == 0) {
			t.Fatal(err, tools)
		}
	}
	// O init real traz plugins embutidos/gerenciados mesmo sem nada acionável;
	// skills, comandos ou MCP expostos continuam reprovando o isolamento.
	for extra, isolated := range map[string]bool{"plugins": true, "skills": false, "slash_commands": false, "mcp_servers": false} {
		p := fakeProvider(t, "claude")
		p.request.Investigation = true
		p.hook = func(ev Event) {
			p.incoming <- Event{"type": "system", "subtype": "init", "tools": []any{}, "mcp_servers": []any{}, "skills": []any{}, extra: []any{Event{"name": "x"}}, "session_id": "temporary"}
			p.incoming <- Event{"type": "result", "subtype": "success", "result": "analysis"}
		}
		if err := p.execute(); (err == nil) != isolated {
			t.Fatal(err, extra)
		}
	}
	for _, motor := range []string{"codex", "claude"} {
		p := fakeProvider(t, motor)
		p.request.Investigation = true
		p.request.Session = "existing"
		if err := p.execute(); err == nil || len(p.sent) != 0 || providerArgs(p.request) != nil {
			t.Fatal(motor)
		}
	}
}

func TestProviderQuotaWindows(t *testing.T) {
	selected := Event{"primary": Event{"usedPercent": 100, "resetsAt": 120}, "secondary": Event{"usedPercent": 100, "resetsAt": 150}}
	result := Event{"rateLimitsByLimitId": Event{"codex": selected}, "rateLimits": Event{"primary": Event{"usedPercent": 100, "resetsAt": 900}}}
	if got := quotaWindows(result, 100); got != 150 {
		t.Fatal(got)
	}
	if got := quotaWindows(result, 160); got != 0 {
		t.Fatal(got)
	}
	result["ordinaryUsageAllowed"] = nil
	if got := quotaWindows(result, 160); got != -1 {
		t.Fatal(got)
	}
	if got := quotaWindows(Event{}, 160); got != -1 {
		t.Fatal(got)
	}
}

// Re-execute this test only as a simulated stdio child. No provider binary,
// Slack request or model call is used.
func TestProviderHelper(t *testing.T) {
	if len(os.Args) < 2 || os.Args[len(os.Args)-2] != "--" {
		return
	}
	mode := os.Args[len(os.Args)-1]
	input := bufio.NewScanner(os.Stdin)
	send := func(ev Event) {
		if err := json.NewEncoder(os.Stdout).Encode(ev); err != nil {
			os.Exit(2)
		}
	}
	for input.Scan() {
		var msg Event
		if json.Unmarshal(input.Bytes(), &msg) != nil {
			os.Exit(2)
		}
		reply := func(r Event) { send(Event{"id": msg["id"], "result": r}) }
		switch msg.Str("method") {
		case "initialize":
			reply(Event{})
		case "initialized":
		case "account/rateLimits/read":
			if mode != "quota" {
				os.Exit(2)
			}
			reply(Event{"rateLimits": Event{"primary": Event{"usedPercent": 100, "resetsAt": float64(time.Now().Unix() + 400)}}})
			return
		case "thread/start":
			if mode != "codex" {
				os.Exit(2)
			}
			reply(Event{"thread": Event{"id": "simulated"}})
		case "turn/start":
			reply(Event{"turn": Event{"id": "turn"}})
			send(Event{"method": "item/completed", "params": Event{"item": Event{"type": "agentMessage", "text": "ok", "phase": "final_answer"}}})
			send(Event{"method": "turn/completed", "params": Event{"turn": Event{"id": "turn", "status": "completed"}}})
			return
		case "":
			if mode != "claude" || msg["type"] != "user" {
				os.Exit(2)
			}
			send(Event{"type": "system", "subtype": "init", "session_id": "simulated"})
			send(Event{"type": "result", "subtype": "success", "result": "ok", "user_message_uuid": msg["uuid"]})
			return
		default:
			os.Exit(2)
		}
	}
}
func TestProviderProcess(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	for _, mode := range []string{"codex", "claude", "quota"} {
		args := []string{exe, "-test.run=^TestProviderHelper$", "--", mode}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if mode == "quota" {
			if got := readCodexReset(ctx, root, args); got <= float64(time.Now().Unix()) {
				t.Fatal(got)
			}
		} else {
			var entries []string
			req := ProviderRequest{Root: root, Prompt: "fixture", Motor: mode, Observe: func(ev Event) error { entries = append(entries, ev.Str("type")); return nil }}
			sid, answer, _, err := runProviderCommand(ctx, req, args)
			if err != nil || !reflect.DeepEqual([]string{sid, answer}, []string{"simulated", "ok"}) || len(entries) == 0 || entries[0] != "murilinho.process" {
				t.Fatal(mode, sid, answer, entries, err)
			}
		}
		cancel()
		files, err := os.ReadDir(root)
		if err != nil || len(files) != 0 {
			t.Fatal("orphaned child marker", files, err)
		}
	}
}

func TestClaudeChromeScope(t *testing.T) {
	approve := func(string, Event) bool { return false }
	for _, tc := range []struct {
		name    string
		request ProviderRequest
		enabled bool
	}{
		{"owner", ProviderRequest{Approve: approve}, true},
		{"resume", ProviderRequest{Approve: approve, Session: "existing"}, true},
		{"reader", ProviderRequest{Approve: approve, Reader: true}, false},
		{"read-only", ProviderRequest{ReadOnly: true}, false},
		{"investigation", ProviderRequest{Investigation: true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.request.Motor = "claude"
			args := providerArgs(tc.request)
			if slices.Contains(args, "--chrome") != tc.enabled || slices.Contains(args, "--no-chrome") == tc.enabled {
				t.Fatalf("unexpected Chrome flags: %v", args)
			}
			if tc.enabled && !slices.Contains(args, "--permission-prompt-tool") {
				t.Fatal("missing host permission prompts")
			}
		})
	}
}
