package app

import (
	"strings"
	"unicode/utf8"

	"murilinho/internal/base"
	"murilinho/internal/engine"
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
		label, limit = "Codex · alteração de arquivo", nativePreview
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
