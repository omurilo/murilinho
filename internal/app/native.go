package app

import (
	"strings"
	"time"
	"unicode/utf8"

	"murilinho/internal/base"
)

const (
	codexCommand = "item/commandExecution/requestApproval"
	codexFile    = "item/fileChange/requestApproval"
	claudeTool   = "can_use_tool"
	maxRefusals  = 8
)

// Only prompts with a concrete, inspectable one-shot action reach the owner.
// Never accept session rules, amended policies or replacement user input.
func nativeDetails(method string, p Event) (string, string) {
	var label string
	var detail Event
	limit := 0
	switch method {
	case messageMethod:
		if p.Str("target") == "" || p.Str("text") == "" {
			return "", ""
		}
		label, _ = messageNotice(p)
		raw := base.JSON(p)
		if raw == "" || utf8.RuneCountInString(raw) > nativeLimit {
			return "", ""
		}
		return label, raw
	case codexCommand:
		if strings.TrimSpace(p.Str("command")) == "" || p.Str("cwd") == "" {
			return "", ""
		}
		label = "Codex · comando"
		detail = Event{"command": p["command"], "cwd": p["cwd"], "reason": p["reason"], "network": p["networkApprovalContext"], "additional_permissions": p["additionalPermissions"]}
	case codexFile:
		changes := base.Items(p["changes"])
		if len(changes) == 0 || p.Has("grantRoot") {
			return "", ""
		}
		for _, change := range changes {
			if change.Str("path") == "" || change.Str("diff") == "" {
				return "", ""
			}
		}
		label, limit = "Codex · alteração de arquivo", nativePreview
		detail = Event{"changes": changes, "reason": p["reason"]}
	case claudeTool:
		if !claudeRequest(p) {
			return "", ""
		}
		name, input := p.Str("tool_name"), base.Map(p["input"])
		if input.Has("dangerouslyDisableSandbox") {
			return "", ""
		}
		switch name {
		case "Bash":
			// Never truncated: the owner must see the whole command.
			if strings.TrimSpace(input.Str("command")) == "" {
				return "", ""
			}
		case "Read", "Edit", "Write":
			if input.Str("file_path") == "" {
				return "", ""
			}
			limit = nativePreview
		default:
			limit = nativePreview
		}
		label = "Claude · " + strings.TrimPrefix(name, "mcp__")
		detail = Event{"tool": name, "input": input, "cwd": p["cwd"], "blocked_path": p["blocked_path"]}
	default:
		return "", ""
	}
	shown, hidden := maskValue("", detail, limit)
	raw := base.JSON(shown)
	if raw == "" || utf8.RuneCountInString(raw) > nativeLimit {
		return "", ""
	}
	if p["_gate_doubt"] == true {
		label += " · ATENÇÃO: uma das duas avaliações viu sinal de ataque"
	}
	if touchesSecret(detail) {
		label += " · ATENÇÃO: pode acessar credenciais"
	}
	if hidden {
		label += " · há trechos ocultos na proposta"
	}
	return label, raw
}

// Interactive tools need an answer from the terminal, not a permission.
func claudeRequest(p Event) bool {
	return p.Str("tool_use_id") != "" && p.Str("cwd") != "" && p.Str("tool_name") != "" && base.Map(p["input"]) != nil && !panelIn(p.Str("tool_name"), "AskUserQuestion", "ExitPlanMode", "EnterPlanMode")
}

// outOfWay asks the specialist in charge. After too many refusals the owner
// decides, as with any other action.
func (s *providerStream) outOfWay(p Event) string {
	if s.request.Refuse == nil || s.refused >= maxRefusals {
		return ""
	}
	return s.request.Refuse(claudeTool, p)
}

func (s *providerStream) claudeApproval(ev Event) error {
	req := base.Map(ev["request"])
	reply := Event{"subtype": "error", "request_id": ev["request_id"], "error": "Manual review required"}
	accepted, refused := false, false
	if req.Str("subtype") == claudeTool && ev.Str("request_id") != "" {
		reply["subtype"] = "success"
		delete(reply, "error")
		message := "Manual review required"
		if !s.request.ReadOnly && !s.request.Investigation && s.ctx.Err() == nil {
			p := Event{"tool_name": req["tool_name"], "input": req["input"], "tool_use_id": req["tool_use_id"], "blocked_path": req["blocked_path"], "cwd": s.request.Root}
			// Neither the gate nor the owner spends the time of the request.
			start := time.Now()
			if why := s.outOfWay(p); why != "" {
				refused = true
				s.refused++
				message = why
			} else if claudeRequest(p) && safeProviderApproval(s.request.Auto, claudeTool, p) {
				accepted = s.ctx.Err() == nil
			} else if label, _ := nativeDetails(claudeTool, p); label != "" {
				accepted = safeProviderApproval(s.request.Approve, claudeTool, p) && s.ctx.Err() == nil
				if !accepted && s.request.Denied != nil {
					if why := s.request.Denied(); why != "" {
						message = why
					}
				}
			} else if s.refused < maxRefusals {
				// Nobody denied this action: it cannot be shown for a decision.
				// Let the turn continue so the model can explain or split it.
				refused = true
				s.refused++
				message = "Ação não executada: não pode ser exibida para aprovação remota. Não tente contornar. Divida em etapas menores e literais ou explique ao usuário o que falta."
			}
			s.deadline = s.deadline.Add(time.Since(start))
			s.alive()
		}
		if accepted {
			reply["response"] = Event{"behavior": "allow", "updatedInput": req["input"]}
		} else {
			reply["response"] = Event{"behavior": "deny", "message": message}
		}
	}
	if err := s.write(Event{"type": "control_response", "response": reply}); err != nil {
		return err
	}
	if !accepted && !refused {
		return providerFailure("approval_required")
	}
	return nil
}

func (c *codexTransport) matchesApproval(method string, p Event) bool {
	session, turn := c.session, c.turn
	if child := c.children[p.Str("threadId")]; child != nil {
		// A subagent of this request asks like the request itself.
		session, turn = p.Str("threadId"), child.turn
	}
	if p.Has("threadId") && p.Str("threadId") != session || p.Has("turnId") && p.Str("turnId") != turn {
		return false
	}
	if p["availableDecisions"] != nil {
		allowed := false
		choices, _ := p["availableDecisions"].([]any)
		for _, v := range choices {
			if v == "accept" {
				allowed = true
			}
		}
		if !allowed {
			return false
		}
	}
	if method == codexFile {
		if p.Str("turnId") == "" || p.Str("threadId") == "" || p.Str("itemId") == "" || p.Has("grantRoot") {
			return false
		}
		p["changes"] = c.files[p.Str("itemId")]
		delete(c.files, p.Str("itemId"))
		return len(base.Items(p["changes"])) > 0
	}
	return true
}
