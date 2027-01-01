package engine

import (
	"time"

	"murilinho/internal/base"
)

const (
	CodexCommand = "item/commandExecution/requestApproval"
	CodexFile    = "item/fileChange/requestApproval"
	ClaudeTool   = "can_use_tool"
	maxRefusals  = 8
)

// Interactive tools need an answer from the terminal, not a permission.
func Askable(p Event) bool {
	return p.Str("tool_use_id") != "" && p.Str("cwd") != "" && p.Str("tool_name") != "" && base.Map(p["input"]) != nil && !base.In(p.Str("tool_name"), "AskUserQuestion", "ExitPlanMode", "EnterPlanMode")
}

// outOfWay asks the specialist in charge. After too many refusals the owner
// decides, as with any other action.
func (s *stream) outOfWay(p Event) string {
	if s.request.Refuse == nil || s.refused >= maxRefusals {
		return ""
	}
	return s.request.Refuse(ClaudeTool, p)
}

func (s *stream) claudeApproval(ev Event) error {
	req := base.Map(ev["request"])
	reply := Event{"subtype": "error", "request_id": ev["request_id"], "error": "Manual review required"}
	accepted, refused := false, false
	if req.Str("subtype") == ClaudeTool && ev.Str("request_id") != "" {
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
			} else if Askable(p) && safely(s.request.Auto, ClaudeTool, p) {
				accepted = s.ctx.Err() == nil
			} else if s.request.Shown != nil && s.request.Shown(ClaudeTool, p) {
				accepted = safely(s.request.Approve, ClaudeTool, p) && s.ctx.Err() == nil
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
		return Failure("approval_required")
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
	if method == CodexFile {
		if p.Str("turnId") == "" || p.Str("threadId") == "" || p.Str("itemId") == "" || p.Has("grantRoot") {
			return false
		}
		p["changes"] = c.files[p.Str("itemId")]
		delete(c.files, p.Str("itemId"))
		return len(base.Items(p["changes"])) > 0
	}
	return true
}
