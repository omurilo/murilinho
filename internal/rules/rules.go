// Package rules decides, by the text of an action alone, what it does: whether
// it only reads, opens a credential, changes a cluster or touches the profile
// of the bot. It also hides credentials from what the owner sees.
//
// It knows no conversation, request or database, and never approves by itself:
// internal/app combines these answers with the mode, the release and the gate.
package rules

import (
	"regexp"
	"strings"

	"murilinho/internal/base"
	"murilinho/internal/engine"
)

// Event is the JSON object of an action, as the engine submitted it.
type Event = base.Object

// Why a released conversation still asks. The owner sees the reason, and one of
// them, changes in a cluster, can also be released for the conversation.
const (
	HeldCluster = "mudança em cluster"
	HeldErase   = "apagar em cluster"
	heldGit     = "push na main, push forçado ou configuração do git"
	heldDelete  = "apagar pastas ou descartar mudanças"
	heldDeploy  = "deploy, processo ou comando de sistema"
	heldSend    = "envio de dados para fora"
	heldCloud   = "mudança em nuvem ou publicação de pacote"
	heldRemote  = "merge, aprovação, pipeline ou mudança pela API"
	HeldSecret  = "possível acesso a credenciais"
	heldRecord  = "gravação de áudio"
	HeldBot     = "arquivos do próprio bot ou configuração do computador"
	heldTool    = "ferramenta fora do trabalho local"
)

type heldRule struct {
	*regexp.Regexp
	why string
}

// HeldSite is the reason for a page that this installation did not list.
const HeldSite = "site fora da lista desta instalação"

// AutoApproved reports what runs without asking in a mode: everything in the
// admin mode, nothing in the asking mode, and plain reads in the other.
func AutoApproved(mode, root, method string, p Event) bool {
	switch mode {
	case engine.ModeAdmin:
		return true
	case engine.ModeAsk:
		return false
	}
	switch method {
	case engine.ClaudeTool:
		return readOnlyTool(root, p.Str("tool_name"), base.Map(p["input"]))
	case engine.CodexCommand:
		return !p.Has("additionalPermissions") && !p.Has("networkApprovalContext") && readOnlyShell(root, p.Str("cwd"), shellBody(p.Str("command")))
	}
	return false
}

func readOnlyTool(root, name string, in Event) bool {
	switch name {
	case "Read":
		return in.Str("file_path") != "" && !secretPath.MatchString(in.Str("file_path"))
	case "Glob", "LS", "TodoWrite", "WebSearch", "BashOutput", "TaskOutput", "ToolSearch", "Skill", "Agent", "Task":
		// Tools used inside a skill or subagent are submitted separately.
		return true
	case "Grep":
		target := resolve(root, in.Str("path"))
		if secretPath.MatchString(target) || secretPath.MatchString(in.Str("glob")) {
			return false
		}
		return in.Str("output_mode") != "content" || !holdsProfile(root, target)
	case "Bash":
		return !in.Has("dangerouslyDisableSandbox") && !in.Has("run_in_background") && readOnlyShell(root, root, in.Str("command"))
	}
	if strings.HasPrefix(name, "mcp__") {
		return readOnlyMCP(name[strings.LastIndex(name, "__")+2:])
	}
	return false
}

func readOnlyMCP(name string) bool {
	read := false
	for _, word := range strings.Split(strings.ToLower(name), "_") {
		switch word {
		case "read", "list", "get", "search", "view", "describe", "whoami", "find":
			read = true
		case "status", "slack", "clickup", "db", "page", "text", "file", "files", "thread", "channel", "channels", "user", "users", "profile", "task", "tasks", "canvas", "public", "and", "private", "members", "reactions", "todos", "comments", "comment", "asset", "assets", "artifact", "artifacts", "meeting", "meetings", "transcript", "bindings", "emojis", "types", "type", "messages", "network", "console", "requests", "tabs", "context", "mcp", "action", "items", "resource", "resources", "issue", "issues", "pull", "request", "query":
		default:
			return false
		}
	}
	return read
}
