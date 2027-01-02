// Package access keeps what the owner delegated to other people: one capability
// for one person, with or without a deadline, and the record of its use. It
// says what a person may ask, never what an action does.
package access

import (
	"database/sql"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/store"
	"murilinho/internal/works"
)

// Event is a Slack message.
type Event = base.Object

// Everything belongs to the owner. A grant delegates one capability to one
// Slack user, optionally for a limited time. Nothing else is delegable.
const (
	Read  = works.Read
	Build = works.Build
)

// Capabilities maps each capability to the local command it unlocks. capRead and capBuild unlock tools.
var Capabilities = map[string]string{Read: "", Build: "", "fila": "queue", "economia": "economy", "modelo": "model", "paralelo": "parallel", "steering": "steering"}

// Order is the order in which they are listed.
var Order = []string{Read, Build, "fila", "economia", "modelo", "paralelo", "steering"}

// Cmd is the command of the owner that lists, gives and takes accesses.
var Cmd = regexp.MustCompile(`^acesso(?: status| (dar|tirar) <@([a-z0-9]+)(?:\|[^>]*)?> ([a-zà-ú]+)(?: ([0-9]{1,3})(m|h|d))?)?$`)

type querier interface {
	QueryRow(string, ...any) *sql.Row
}

// Holds reports a capability still in force.
func Holds(q querier, user, capability string) bool {
	var ok bool
	return user != "" && user != event.Owner && q.QueryRow("SELECT EXISTS(SELECT 1 FROM access_grants WHERE user=? AND capability=? AND (expires_at=0 OR expires_at>?))", user, capability, store.Now()).Scan(&ok) == nil && ok
}

// Guest reports a request of someone other than the owner.
//
// A third party reaches the bot only by its DM or by an explicit mention.
func Guest(e Event) bool {
	return base.In(e.Str("kind"), "bot_dm", "bot_mention") && event.SlackID.MatchString(e.Str("user")) && e.Str("user") != event.Owner && e.Str("user") != event.BotUser && !e.Has("bot_id") && !e.Has("bot")
}

// Delegated reports a request of someone who may use tools, at least to read.
func Delegated(q querier, e Event) bool {
	return Guest(e) && (Holds(q, e.Str("user"), Read) || Holds(q, e.Str("user"), Build))
}

// Builds reports a request of someone who may change code and open pull requests.
func Builds(q querier, e Event) bool { return Guest(e) && Holds(q, e.Str("user"), Build) }

// Audit records who received, lost or used a capability.
func Audit(tx *sql.Tx, action, user, capability string, expires float64, source string) error {
	_, err := tx.Exec("INSERT INTO access_audit(at,action,user,capability,expires_at,source) VALUES(?,?,?,?,?,?)", store.Now(), action, user, capability, expires, source)
	return err
}

// Command runs Cmd.
func Command(tx *sql.Tx, m []string, source string) (string, error) {
	if m[1] == "" {
		return accessStatus(tx)
	}
	user, capability := strings.ToUpper(m[2]), m[3]
	if !event.SlackID.MatchString(user) || user == event.Owner || user == event.BotUser {
		return "Escolha outra pessoa. Você já tem todos os acessos.", nil
	}
	if m[1] == "tirar" {
		if capability != "tudo" {
			if _, ok := Capabilities[capability]; !ok {
				return accessHelp(), nil
			}
		}
		rows, err := store.Rows(tx, "SELECT capability FROM access_grants WHERE user=? AND (?='tudo' OR capability=?)", user, capability, capability)
		if err != nil {
			return "", err
		}
		for _, r := range rows {
			if err = Audit(tx, "revoke", user, r.Str("capability"), 0, source); err != nil {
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
	if _, ok := Capabilities[capability]; !ok {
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
	if err := Audit(tx, "grant", user, capability, expires, source); err != nil {
		return "", err
	}
	return fmt.Sprintf("<@%s> agora tem %s, %s. %s", user, capability, until, Note(capability)), nil
}

// Note explains a capability to the owner.
func Note(capability string) string {
	if capability == Read {
		return "Os pedidos dessa pessoa rodam com ferramentas só para consulta. Leituras conhecidas passam, comandos de consulta não reconhecidos ela mesma aprova, e alterações, arquivos e credenciais continuam vindo para você."
	}
	if capability == Build {
		return "Ela pode me pedir mudanças de código em qualquer repositório: editar numa cópia de trabalho, testar, dar push em branch de trabalho e abrir ou editar PR. Inclui consultas. Merge, aprovação de PR, deploy, cluster, credenciais, mensagens, conectores e os arquivos do bot continuam vindo para você. Commits e PRs saem com a sua conta do GitHub."
	}
	return "Ela pode usar esse comando me chamando por DM ou menção."
}
func accessHelp() string {
	return "Acessos que você pode delegar: " + strings.Join(Order, ", ") + ". Exemplo: acesso dar @pessoa leitura 2h, ou acesso dar @pessoa implementar 7d para mudança de código e PR. Para retirar: acesso tirar @pessoa leitura, ou tudo."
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
