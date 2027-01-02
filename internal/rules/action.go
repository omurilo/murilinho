package rules

import (
	"strings"
	"unicode/utf8"

	"murilinho/internal/base"
	"murilinho/internal/engine"
)

// describe returns the title and the content of an engine action. An empty
// title means it cannot be shown, and then it never runs.
//
// Only prompts with a concrete, inspectable one-shot action reach the owner.
// Never accept session rules, amended policies or replacement user input.
func Describe(method string, p Event) (string, string) {
	var label string
	var detail Event
	limit := 0
	switch method {
	case engine.CodexCommand:
		if strings.TrimSpace(p.Str("command")) == "" || p.Str("cwd") == "" {
			return "", ""
		}
		label = "Codex · comando"
		detail = Event{"command": p["command"], "cwd": p["cwd"], "reason": p["reason"], "network": p["networkApprovalContext"], "additional_permissions": p["additionalPermissions"]}
	case engine.CodexFile:
		changes := base.Items(p["changes"])
		if len(changes) == 0 || p.Has("grantRoot") {
			return "", ""
		}
		for _, change := range changes {
			if change.Str("path") == "" || change.Str("diff") == "" {
				return "", ""
			}
		}
		label, limit = "Codex · alteração de arquivo", previewLimit
		detail = Event{"changes": changes, "reason": p["reason"]}
	case engine.ClaudeTool:
		if !engine.Askable(p) {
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
			limit = previewLimit
		default:
			limit = previewLimit
		}
		label = "Claude · " + strings.TrimPrefix(name, "mcp__")
		detail = Event{"tool": name, "input": input, "cwd": p["cwd"], "blocked_path": p["blocked_path"]}
	default:
		return "", ""
	}
	shown, hidden := MaskValue("", detail, limit)
	raw := base.JSON(shown)
	if raw == "" || utf8.RuneCountInString(raw) > TextLimit {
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
