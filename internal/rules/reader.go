package rules

import (
	"regexp"
	"strings"

	"murilinho/internal/base"
	"murilinho/internal/engine"
)

// Commands a reader may not approve alone. A match only sends the decision to
// the owner, so false positives are safe.
var changingShell = regexp.MustCompile(`(?i)(^|[\s;&|(=/])(rm|rmdir|mv|cp|dd|chmod|chown|ln|tee|touch|mkdir|truncate|kill|pkill|killall|sudo|su|ssh|scp|rsync|curl|wget|nc|python[0-9.]*|node|ruby|perl|php|bash|sh|zsh|eval|exec|source|xargs|make|npm|npx|pnpm|yarn|pip[0-9.]*|brew|terraform|tofu|helm|vault|docker|open|osascript|launchctl|crontab|murilinho|start\.sh|flashctl|argocd|psql|mysql|mongosh|redis-cli|awk|gawk|sed|env|nohup|timeout|watch|tmux|screen|vi|vim|nano|patch|tar|zip|unzip|gzip|gunzip|install|go|cargo|java|deno|bun|swift|lua|sqlite3|gpg|openssl|security|defaults|diskutil|networksetup|pbcopy|pbpaste|mail|sendmail|telnet|ftp|sftp|socat|git)([\s;&|)]|$)|[<>` + "`" + `]|\$\(|(^|[\s=])-{0,2}(apply|delete|destroy|patch|replace|create|edit|scale|rollout|drain|cordon|uncordon|taint|label|annotate|exec|set|unset|push|commit|merge|rebase|reset|checkout|switch|restore|clean|install|upgrade|uninstall|put|update|remove|run|start|stop|restart|approve|close|reopen|comment|review|port-forward|attach|debug|expose|autoscale|api|terminate|revoke|rotate|detach|disable|enable|modify|associate|disassociate|register|deregister|invoke|send|publish|post|write|import|sync|deploy|promote|rollback|cancel|rerun|trigger|play|retry|add|del|drop|insert|alter|grant|login|logout|auth|config|secret|secrets|force|admin)(-[a-z-]+)?([\s=]|$)`)

// ReaderMay reports an action that a reader decides alone.
//
// A reader decides alone only on a shell command that does not look like a
// change. File edits, other tools and anything near credentials go to the owner.
func ReaderMay(method string, p Event) bool {
	cmd := ""
	switch method {
	case engine.CodexCommand:
		cmd = p.Str("command")
		if p.Has("additionalPermissions") {
			return false
		}
	case engine.ClaudeTool:
		in := base.Map(p["input"])
		if p.Str("tool_name") != "Bash" || in.Has("dangerouslyDisableSandbox") || in.Has("run_in_background") {
			return false
		}
		cmd = in.Str("command")
	default:
		return false
	}
	return strings.TrimSpace(cmd) != "" && !NamesSecret(cmd) && !changingShell.MatchString(cmd)
}
