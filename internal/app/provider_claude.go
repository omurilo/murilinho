package app

import (
	"crypto/rand"
	"fmt"
	"strings"
	"time"

	"murilinho/internal/base"
)

func providerComputerDenied(raw any) bool {
	value := providerJSON(raw)
	return strings.Contains(value, "computer use was not approved") || strings.Contains(value, "computer use is not approved")
}

// computerTool keeps ordinary results out of the check. Reading a file that
// quotes the denial is not a denial.
func computerTool(name string, failed bool) bool {
	return strings.HasPrefix(name, "mcp__") && (failed || strings.Contains(strings.ToLower(name), "computer"))
}

func claudeMessage(id, text string) Event {
	return Event{"type": "user", "uuid": id, "message": Event{"role": "user", "content": text}, "parent_tool_use_id": nil, "priority": "next"}
}

func (s *providerStream) claudeContent(ev Event) error {
	kind := ev.Str("type")
	msg := base.Map(ev["message"])
	blocks, ok := msg["content"].([]any)
	if !ok {
		return nil
	}
	var filtered []any
	denied := false
	for _, block := range blocks {
		item := base.Map(block)
		if s.request.Investigation && strings.Contains(item.Str("type"), "tool") {
			return providerFailure("isolation_unconfirmed")
		}
		switch item.Str("type") {
		case "text":
			if kind == "assistant" {
				filtered = append(filtered, Event{"type": "text", "text": item.Str("text")})
			}
		case "tool_use":
			if kind == "assistant" {
				if s.tools == nil {
					s.tools = map[string]string{}
				}
				s.tools[item.Str("id")] = item.Str("name")
				filtered = append(filtered, Event{"type": "tool_use", "id": item.Str("id"), "name": item.Str("name"), "input": item["input"]})
			}
		case "tool_result":
			if kind == "user" {
				filtered = append(filtered, Event{"type": "tool_result", "tool_use_id": item.Str("tool_use_id"), "is_error": item["is_error"], "content": item["content"]})
				denied = denied || computerTool(s.tools[item.Str("tool_use_id")], item.Has("is_error")) && providerComputerDenied(item["content"])
			}
		}
	}
	if len(filtered) > 0 {
		if err := s.observe(Event{"type": kind, "message": Event{"content": filtered}}); err != nil {
			return err
		}
	}
	if denied {
		return providerFailure("computer_use")
	}
	return nil
}

// ownTurn is a turn the CLI opens by itself. A resumed session first reports
// the background tasks that died with it, and that is not the answer.
func ownTurn(ev Event) bool {
	ids, _ := ev["user_message_uuids"].([]any)
	return len(ids) == 0 && ev.Str("user_message_uuid") == "" && base.Map(ev["origin"]).Str("kind") == "task-notification"
}

// claudeAgents counts the subagents that die with the CLI process. Shell
// commands do not count: a server left running would never let the request end.
func claudeAgents(ev Event) (n int) {
	tasks, _ := ev["tasks"].([]any)
	for _, raw := range tasks {
		if kind := base.Map(raw).Str("task_type"); kind == "local_agent" || kind == "local_workflow" {
			n++
		}
	}
	return n
}

// agentNotice is how long the CLI has to open the turn that reports a finished
// subagent. It opens in under a second, or never when the open turn already
// received the news.
var agentNotice = 5 * time.Second

func (s *providerStream) claude() error {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return providerFailure("transport_error")
	}
	b[6] = b[6]&15 | 64
	b[8] = b[8]&63 | 128
	first := fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
	pending := map[string]bool{first: true}
	steered := false
	isolated := false
	// The engine may answer and leave subagents working. Closing the CLI would
	// kill them, so the request stays open and the last answer is the one sent.
	agents, turning := 0, true
	var notice time.Time
	if err := s.observe(Event{"type": "murilinho.turn", "active": true}); err != nil {
		return err
	}
	if err := s.write(claudeMessage(first, s.request.Prompt)); err != nil {
		return err
	}
	for {
		ev, err := s.read()
		if err != nil {
			return err
		}
		if sid := ev.Str("session_id"); sid != "" {
			if s.session != "" && s.session != sid {
				return providerFailure("invalid_resume")
			}
			s.session = sid
		}
		switch ev.Str("type") {
		case "rate_limit_event":
			_ = s.observe(Event{"type": "rate_limit_event", "rate_limit_info": ev["rate_limit_info"]})
		case "control_request":
			if err := s.claudeApproval(ev); err != nil {
				return err
			}
		case "system":
			if ev.Str("subtype") == "background_tasks_changed" {
				left := claudeAgents(ev)
				if left < agents {
					notice = time.Now().Add(agentNotice)
				}
				agents = left
			}
			if ev.Str("subtype") == "init" {
				turning = true
				if s.request.Investigation {
					tools, ok := ev["tools"].([]any)
					// Plugins sempre aparecem (embutidos e gerenciados pela organização
					// não têm como ser desligados); o isolamento é medido pelo que o
					// modelo consegue acionar: ferramentas, MCP, skills e comandos.
					if !ok || len(tools) > 0 || ev.Has("mcp_servers") || ev.Has("skills") || ev.Has("slash_commands") {
						return providerFailure("isolation_unconfirmed")
					}
					isolated = true
					continue
				}
				if err = s.observe(Event{"type": "system", "subtype": "init", "session_id": s.session}); err != nil {
					return err
				}
			}
		case "assistant", "user":
			if err = s.claudeContent(ev); err != nil {
				return err
			}
			if id := ev.Str("uuid"); ev["isReplay"] == true && s.tracked[id] == "sent" {
				if err = s.mark(id, "accepted"); err != nil {
					return err
				}
			}
		case "result":
			if s.request.Investigation && !isolated {
				return providerFailure("isolation_unconfirmed")
			}
			own := ownTurn(ev)
			if own && len(pending) > 0 {
				continue
			}
			if ev.Has("is_error") || ev.Str("subtype") != "success" {
				return s.fail(ev, "")
			}
			if denials, _ := ev["permission_denials"].([]any); len(denials) > s.refused {
				return providerFailure("permission_denied")
			}
			if s.usage == nil {
				s.usage = map[string]int{}
			}
			if cost, ok := percent(ev["total_cost_usd"]); ok && cost < 1e8 {
				s.usage["cost_micro_usd"] = int(cost*1e6 + 0.5)
			}
			for k, v := range providerUsage(ev["usage"]) {
				s.usage[k] += v
			}
			ids, _ := ev["user_message_uuids"].([]any)
			if len(ids) == 0 && ev.Str("user_message_uuid") != "" {
				ids = []any{ev.Str("user_message_uuid")}
			}
			if len(ids) == 0 && !own {
				if steered {
					return providerFailure("uncorrelated_result")
				}
				delete(pending, first)
			}
			for _, raw := range ids {
				id, _ := raw.(string)
				if !pending[id] {
					continue
				}
				delete(pending, id)
				if s.tracked[id] != "" {
					if err = s.mark(id, "answered"); err != nil {
						return err
					}
				}
			}
			if text := ev.Str("result"); len(pending) == 0 && (!own || strings.TrimSpace(text) != "") {
				s.answer = text
			}
			turning = false
			if !notice.IsZero() {
				notice = time.Now().Add(agentNotice)
			}
		}
		if len(pending) == 0 && !turning && agents == 0 && time.Now().After(notice) {
			return nil
		}
		for _, ctrl := range s.controls() {
			id := ctrl.Str("id")
			if s.tracked[id] != "" {
				continue
			}
			if ctrl.Str("model") != "" {
				if err = s.mark(id, "rejected"); err != nil {
					return err
				}
				continue
			}
			if err = s.mark(id, "sent"); err != nil {
				return err
			}
			pending[id] = true
			steered = true
			if err = s.write(claudeMessage(id, ctrl.Str("text"))); err != nil {
				return err
			}
		}
	}
}
