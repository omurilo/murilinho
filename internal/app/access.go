package app

import (
	"database/sql"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"murilinho/internal/base"
	"murilinho/internal/engine"
	"murilinho/internal/event"
	"murilinho/internal/rules"
	"murilinho/internal/store"
	"murilinho/internal/works"
)

// Everything belongs to the owner. A grant delegates one capability to one
// Slack user, optionally for a limited time. Nothing else is delegable.
const (
	capRead  = works.Read
	capBuild = works.Build
)

// Capability name to the local command it unlocks. capRead and capBuild unlock tools.
var capabilities = map[string]string{capRead: "", capBuild: "", "fila": "queue", "economia": "economy", "modelo": "model", "paralelo": "parallel", "steering": "steering"}
var capabilityOrder = []string{capRead, capBuild, "fila", "economia", "modelo", "paralelo", "steering"}

var accessCmd = regexp.MustCompile(`^acesso(?: status| (dar|tirar) <@([a-z0-9]+)(?:\|[^>]*)?> ([a-zà-ú]+)(?: ([0-9]{1,3})(m|h|d))?)?$`)

type querier interface {
	QueryRow(string, ...any) *sql.Row
}

func holds(q querier, user, capability string) bool {
	var ok bool
	return user != "" && user != event.Owner && q.QueryRow("SELECT EXISTS(SELECT 1 FROM access_grants WHERE user=? AND capability=? AND (expires_at=0 OR expires_at>?))", user, capability, store.Now()).Scan(&ok) == nil && ok
}

// A third party reaches the bot only by its DM or by an explicit mention.
func guestEvent(e Event) bool {
	return base.In(e.Str("kind"), "bot_dm", "bot_mention") && event.SlackID.MatchString(e.Str("user")) && e.Str("user") != event.Owner && e.Str("user") != event.BotUser && !e.Has("bot_id") && !e.Has("bot")
}
func delegated(q querier, e Event) bool {
	return guestEvent(e) && (holds(q, e.Str("user"), capRead) || holds(q, e.Str("user"), capBuild))
}

// builds reports a request of someone who may change code and open pull requests.
func builds(q querier, e Event) bool { return guestEvent(e) && holds(q, e.Str("user"), capBuild) }

func accessAudit(tx *sql.Tx, action, user, capability string, expires float64, source string) error {
	_, err := tx.Exec("INSERT INTO access_audit(at,action,user,capability,expires_at,source) VALUES(?,?,?,?,?,?)", store.Now(), action, user, capability, expires, source)
	return err
}

func accessCommand(tx *sql.Tx, m []string, source string) (string, error) {
	if m[1] == "" {
		return accessStatus(tx)
	}
	user, capability := strings.ToUpper(m[2]), m[3]
	if !event.SlackID.MatchString(user) || user == event.Owner || user == event.BotUser {
		return "Escolha outra pessoa. Você já tem todos os acessos.", nil
	}
	if m[1] == "tirar" {
		if capability != "tudo" {
			if _, ok := capabilities[capability]; !ok {
				return accessHelp(), nil
			}
		}
		rows, err := store.Rows(tx, "SELECT capability FROM access_grants WHERE user=? AND (?='tudo' OR capability=?)", user, capability, capability)
		if err != nil {
			return "", err
		}
		for _, r := range rows {
			if err = accessAudit(tx, "revoke", user, r.Str("capability"), 0, source); err != nil {
				return "", err
			}
		}
		if _, err = tx.Exec("DELETE FROM access_grants WHERE user=? AND (?='tudo' OR capability=?)", user, capability, capability); err != nil {
			return "", err
		}
		if len(rows) == 0 {
			return "<@" + user + "> não tinha esse acesso.", nil
		}
		return fmt.Sprintf("Acesso retirado de <@%s>: %s. Vale já para as próximas ações, inclusive de pedidos em andamento.", user, capability), nil
	}
	if _, ok := capabilities[capability]; !ok {
		return accessHelp(), nil
	}
	expires, until := 0.0, "sem prazo"
	if m[4] != "" {
		n, _ := strconv.Atoi(m[4])
		d := time.Duration(n) * map[string]time.Duration{"m": time.Minute, "h": time.Hour, "d": 24 * time.Hour}[m[5]]
		if d <= 0 {
			return "Use um prazo como 30m, 2h ou 7d.", nil
		}
		expires = store.Now() + d.Seconds()
		until = "até " + time.Unix(int64(expires), 0).Format("02/01 15:04")
	}
	if _, err := tx.Exec("INSERT OR REPLACE INTO access_grants(user,capability,expires_at,created) VALUES(?,?,?,?)", user, capability, expires, store.Now()); err != nil {
		return "", err
	}
	if err := accessAudit(tx, "grant", user, capability, expires, source); err != nil {
		return "", err
	}
	return fmt.Sprintf("<@%s> agora tem %s, %s. %s", user, capability, until, capabilityNote(capability)), nil
}

func capabilityNote(capability string) string {
	if capability == capRead {
		return "Os pedidos dessa pessoa rodam com ferramentas só para consulta. Leituras conhecidas passam, comandos de consulta não reconhecidos ela mesma aprova, e alterações, arquivos e credenciais continuam vindo para você."
	}
	if capability == capBuild {
		return "Ela pode me pedir mudanças de código em qualquer repositório: editar numa cópia de trabalho, testar, dar push em branch de trabalho e abrir ou editar PR. Inclui consultas. Merge, aprovação de PR, deploy, cluster, credenciais, mensagens, conectores e os arquivos do bot continuam vindo para você. Commits e PRs saem com a sua conta do GitHub."
	}
	return "Ela pode usar esse comando me chamando por DM ou menção."
}
func accessHelp() string {
	return "Acessos que você pode delegar: " + strings.Join(capabilityOrder, ", ") + ". Exemplo: acesso dar @pessoa leitura 2h, ou acesso dar @pessoa implementar 7d para mudança de código e PR. Para retirar: acesso tirar @pessoa leitura, ou tudo."
}
func accessStatus(tx *sql.Tx) (string, error) {
	rows, err := store.Rows(tx, "SELECT user,capability,expires_at FROM access_grants WHERE expires_at=0 OR expires_at>? ORDER BY user,capability", store.Now())
	if err != nil {
		return "", err
	}
	if len(rows) == 0 {
		return "Nenhum acesso delegado. Só você executa comandos e ferramentas. As outras pessoas recebem resposta sem ferramentas, e pedidos de ação chegam a você.\n" + accessHelp(), nil
	}
	out := "Acessos delegados:"
	for _, r := range rows {
		until := "sem prazo"
		if x := store.Float(r["expires_at"]); x > 0 {
			until = "até " + time.Unix(int64(x), 0).Format("02/01 15:04")
		}
		out += fmt.Sprintf("\n<@%s> · %s · %s", r.Str("user"), r.Str("capability"), until)
	}
	return out + "\nTodo o resto continua só com você.", nil
}

// A delegated local command runs exactly as the owner's, and is audited.
func delegatedCommand(tx *sql.Tx, id int64, e Event) (string, error) {
	if !guestEvent(e) || e.Has("files") || e.Has("attachments") || e.Has("subtype") || e.Has("edited") {
		return "", nil
	}
	text := strings.ToLower(strings.TrimSpace(event.Mention.ReplaceAllString(e.Str("text"), "")))
	key, _ := matchCommand(text)
	for capability, cmd := range capabilities {
		if cmd == "" || cmd != key || !holds(tx, e.Str("user"), capability) {
			continue
		}
		if err := accessAudit(tx, "use", e.Str("user"), capability, 0, event.Key(e)); err != nil {
			return "", err
		}
		as := Event{"kind": "request", "user": event.Owner, "channel": e.Str("channel"), "thread_ts": event.Thread(e), "ts": e.Str("ts"), "text": text}
		return command(tx, id, as)
	}
	return "", nil
}

// Commands a reader may not approve alone. A match only sends the decision to
// the owner, so false positives are safe.
var changingShell = regexp.MustCompile(`(?i)(^|[\s;&|(=/])(rm|rmdir|mv|cp|dd|chmod|chown|ln|tee|touch|mkdir|truncate|kill|pkill|killall|sudo|su|ssh|scp|rsync|curl|wget|nc|python[0-9.]*|node|ruby|perl|php|bash|sh|zsh|eval|exec|source|xargs|make|npm|npx|pnpm|yarn|pip[0-9.]*|brew|terraform|tofu|helm|vault|docker|open|osascript|launchctl|crontab|murilinho|start\.sh|flashctl|argocd|psql|mysql|mongosh|redis-cli|awk|gawk|sed|env|nohup|timeout|watch|tmux|screen|vi|vim|nano|patch|tar|zip|unzip|gzip|gunzip|install|go|cargo|java|deno|bun|swift|lua|sqlite3|gpg|openssl|security|defaults|diskutil|networksetup|pbcopy|pbpaste|mail|sendmail|telnet|ftp|sftp|socat|git)([\s;&|)]|$)|[<>` + "`" + `]|\$\(|(^|[\s=])-{0,2}(apply|delete|destroy|patch|replace|create|edit|scale|rollout|drain|cordon|uncordon|taint|label|annotate|exec|set|unset|push|commit|merge|rebase|reset|checkout|switch|restore|clean|install|upgrade|uninstall|put|update|remove|run|start|stop|restart|approve|close|reopen|comment|review|port-forward|attach|debug|expose|autoscale|api|terminate|revoke|rotate|detach|disable|enable|modify|associate|disassociate|register|deregister|invoke|send|publish|post|write|import|sync|deploy|promote|rollback|cancel|rerun|trigger|play|retry|add|del|drop|insert|alter|grant|login|logout|auth|config|secret|secrets|force|admin)(-[a-z-]+)?([\s=]|$)`)

// A reader decides alone only on a shell command that does not look like a
// change. File edits, other tools and anything near credentials go to the owner.
func readerMayApprove(method string, p Event) bool {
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
	return strings.TrimSpace(cmd) != "" && !rules.NamesSecret(cmd) && !changingShell.MatchString(cmd)
}

// Tells the owner that a person without access asked for something to be done.
func ownerAsk(tx *sql.Tx, j Job, e Event) error {
	place, thread := event.ApprovalPlace(Event{})
	now := store.Now()
	body := fmt.Sprintf("<@%s> me pediu algo que só você pode liberar · Pedido #%d", e.Str("user"), j.ID)
	if v := noticeLine(e.Str("text"), 300); v != "" {
		body += "\nPedido: " + v
	}
	if link := e.Str("permalink"); strings.HasPrefix(link, "https://") && !strings.ContainsAny(link, " <>|") {
		body += "\n" + link
	}
	who := e.Str("user")
	switch {
	case builds(tx, e):
		body += "\nIsso ficou fora do acesso implementar dessa pessoa."
	case delegated(tx, e):
		body += fmt.Sprintf("\nO acesso dessa pessoa é só de leitura. Para liberar mudança de código e PR, envie acesso dar <@%s> implementar 1d e peça para ela repetir.", who)
	default:
		body += fmt.Sprintf("\nRespondi sem ferramentas. Para liberar por um tempo, envie acesso dar <@%s> leitura 1h para consultas, ou acesso dar <@%s> implementar 1d para mudança de código e PR, e peça para a pessoa repetir.", who, who)
	}
	body += " Para fazer você mesmo, me peça nesta conversa."
	key := fmt.Sprintf("access:%d", j.ID)
	_, err := tx.Exec("INSERT OR IGNORE INTO jobs(event_key,event,status,response,created,updated,conversation,kind) VALUES(?,?,'ready',?,?,?,?,'system_notice')", "notice:"+key, base.JSON(Event{"channel": place, "thread_ts": thread, "kind": "system_notice", "ts": fmt.Sprint(now), "text": ""}), body, now, now, "system:"+key)
	return err
}
