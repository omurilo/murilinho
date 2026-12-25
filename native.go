package main

import (
	"strings"
	"time"
)

const (
	codexCommand = "item/commandExecution/requestApproval"
	codexFile    = "item/fileChange/requestApproval"
	claudeTool   = "can_use_tool"
)

// Only prompts with a concrete, inspectable one-shot action reach the owner.
// Never accept session rules, amended policies or replacement user input.
func nativeDetails(method string, p Event) (string, string) {
	var label string
	var detail Event
	switch method {
	case codexCommand:
		if strings.TrimSpace(p.str("command")) == "" || p.str("cwd") == "" {
			return "", ""
		}
		label = "Codex · comando"
		detail = Event{"command": p["command"], "cwd": p["cwd"], "reason": p["reason"], "network": p["networkApprovalContext"], "additional_permissions": p["additionalPermissions"]}
	case codexFile:
		changes := slackItems(p["changes"])
		if len(changes) == 0 || p.has("grantRoot") {
			return "", ""
		}
		for _, change := range changes {
			if change.str("path") == "" || change.str("diff") == "" {
				return "", ""
			}
		}
		label = "Codex · alteração de arquivo"
		detail = Event{"changes": changes, "reason": p["reason"]}
	case claudeTool:
		name := p.str("tool_name")
		input := providerObject(p["input"])
		if p.str("tool_use_id") == "" || len(input) == 0 || p.str("cwd") == "" {
			return "", ""
		}
		switch name {
		case "Bash":
			if strings.TrimSpace(input.str("command")) == "" || input.has("dangerouslyDisableSandbox") {
				return "", ""
			}
		case "Read", "Edit", "Write":
			if input.str("file_path") == "" {
				return "", ""
			}
		default:
			return "", ""
		}
		label = "Claude · " + name
		detail = Event{"tool": name, "input": input, "cwd": p["cwd"], "blocked_path": p["blocked_path"]}
	default:
		return "", ""
	}
	raw := panelJSON(detail)
	if raw == "" || sensitiveCommand.MatchString(raw) || panelUnsafe(raw) {
		return "", ""
	}
	return label, raw
}

func (s *providerStream) claudeApproval(ev Event) error {
	req := providerObject(ev["request"])
	reply := Event{"subtype": "error", "request_id": ev["request_id"], "error": "Manual review required"}
	accepted := false
	if req.str("subtype") == claudeTool && ev.str("request_id") != "" {
		reply["subtype"] = "success"
		reply["response"] = Event{"behavior": "deny", "message": "Manual review required"}
		if !s.request.ReadOnly && !s.request.Investigation && s.ctx.Err() == nil {
			p := Event{"tool_name": req["tool_name"], "input": req["input"], "tool_use_id": req["tool_use_id"], "blocked_path": req["blocked_path"], "cwd": s.request.Root}
			if label, _ := nativeDetails(claudeTool, p); label != "" {
				start := time.Now()
				accepted = safeProviderApproval(s.request.Approve, claudeTool, p) && s.ctx.Err() == nil
				s.deadline = s.deadline.Add(time.Since(start))
			}
		}
		if accepted {
			reply["response"] = Event{"behavior": "allow", "updatedInput": req["input"]}
		}
	}
	if err := s.write(Event{"type": "control_response", "response": reply}); err != nil {
		return err
	}
	if !accepted {
		return providerFailure("approval_required")
	}
	return nil
}

func (c *codexTransport) matchesApproval(method string, p Event) bool {
	if p.has("threadId") && p.str("threadId") != c.session || p.has("turnId") && p.str("turnId") != c.turn {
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
		if p.str("turnId") == "" || p.str("threadId") == "" || p.str("itemId") == "" || p.has("grantRoot") {
			return false
		}
		p["changes"] = c.files[p.str("itemId")]
		delete(c.files, p.str("itemId"))
		label, _ := nativeDetails(method, p)
		return label != ""
	}
	return true
}
