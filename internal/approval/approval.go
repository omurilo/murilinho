// Package approval asks the owner before an action and keeps the answer: the
// proposal, who may decide, the deadline, the single use and the audit. It also
// writes what the owner reads and the buttons below it.
//
// It never runs the action and never resumes a request: internal/app does.
package approval

import (
	"database/sql"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"murilinho/internal/access"
	"murilinho/internal/base"
	"murilinho/internal/engine"
	"murilinho/internal/event"
	"murilinho/internal/rules"
	"murilinho/internal/store"
)

// Event is a Slack message, an action or a block of a message.
type Event = base.Object

// ConfigScope is a change of settings of the bot, decided in the panel or by
// command. ToolScope is one action of the engine.
const ConfigScope = "murilinho_config"
const ToolScope = "provider_command"

// How long a tool approval waits for the owner, in minutes.
const DefaultMinutes, MinMinutes, MaxMinutes = 90, 5, 480

// TTLCmd is the command that changes the deadline.
var TTLCmd = regexp.MustCompile(`^prazo(?: (status|[0-9]+m?|[0-9]+h(?:[0-9]+m)?))?$`)

// Minutes is the deadline in use.
func Minutes(tx *sql.Tx) int64 {
	n, err := strconv.ParseInt(store.Conf(tx, "approval_minutes", ""), 10, 64)
	if err != nil || n < MinMinutes || n > MaxMinutes {
		return DefaultMinutes
	}
	return n
}
func ttlText(minutes int64) string {
	h, m := minutes/60, minutes%60
	switch {
	case h == 0:
		return fmt.Sprintf("%d minutos", m)
	case m == 0:
		return fmt.Sprintf("%dh", h)
	}
	return fmt.Sprintf("%dh%02dmin", h, m)
}

// SetTTL runs TTLCmd.
func SetTTL(tx *sql.Tx, v string) (string, error) {
	if v != "" && v != "status" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			d, e := time.ParseDuration(v)
			if e != nil {
				n = 0
			} else {
				n = int64(d / time.Minute)
			}
		}
		if n < MinMinutes || n > MaxMinutes {
			return "Use um prazo de 5 minutos a 8 horas, como prazo 90 ou prazo 1h30m.", nil
		}
		if _, err = tx.Exec("INSERT OR REPLACE INTO config VALUES('approval_minutes',?)", strconv.FormatInt(n, 10)); err != nil {
			return "", err
		}
	}
	return "Prazo das aprovações de ferramenta: " + ttlText(Minutes(tx)) + ". Vale para os próximos pedidos de aprovação.", nil
}

// Refused is an answer for the person, not a failure of the program.
type Refused string

func (e Refused) Error() string { return string(e) }

// CanPropose reports a request idle enough to receive a proposal of settings.
func CanPropose(s string) bool {
	return base.In(s, "needs_review", "failed", "uncertain", "done", "pending", "retry_wait", "held_upgrade")
}

// DecisionCmd is the answer written by hand.
var DecisionCmd = regexp.MustCompile("(?i)^\\s*(autorizar|negar|revogar) #([1-9][0-9]*) #([1-9][0-9]*)\\s*$")

// Audit records a step of an approval, in the name of the owner.
func Audit(tx *sql.Tx, id, aid int64, action, source string) error {
	return authAuditAs(tx, event.Owner, id, aid, action, source)
}
func authAuditAs(tx *sql.Tx, actor string, id, aid int64, action, source string) error {
	if err := store.Exec(tx, "INSERT INTO authorization_versions VALUES(?,1) ON CONFLICT(job_id) DO UPDATE SET version=version+1", id); err != nil {
		return err
	}
	return store.Exec(tx, "INSERT INTO authorization_audit(job_id,authorization_id,at,action,actor,source) VALUES(?,?,?,?,?,?)", id, aid, store.Now(), action, actor, source)
}

// Active reports a request still running in that execution.
func Active(tx *sql.Tx, id, run int64) bool {
	var v int
	return run > 0 && tx.QueryRow("SELECT 1 FROM jobs j JOIN job_runs r ON r.job_id=j.id WHERE j.id=? AND j.status='running' AND r.id=? AND r.finished IS NULL", id, run).Scan(&v) == nil
}

// Propose opens an approval. A new one replaces those still waiting.
func Propose(tx *sql.Tx, id int64, text string, ttl, run int64, method string) (int64, error) {
	job, err := store.One(tx, "SELECT event,status FROM jobs WHERE id=?", id)
	if err != nil {
		return 0, err
	}
	// A delegated request only ever proposes actions of its own execution.
	if e := base.Parse(job.Str("event")); !event.FromOwner(e) && !(run != 0 && access.Delegated(tx, e)) {
		return 0, Refused("Autoria do pedido não confirmada.")
	}
	text = strings.TrimSpace(text)
	n := utf8.RuneCountInString(text)
	if n < 10 || run == 0 && (n > 1000 || rules.LooksSecret(text)) || n > rules.TextLimit {
		return 0, Refused("Use uma proposta de 10 a 1000 caracteres sem credenciais.")
	}
	// Panel proposals keep the fixed choices. Tool approvals use the owner's setting.
	if run == 0 && ttl != 5 && ttl != 15 && ttl != 30 && ttl != 60 || run != 0 && (ttl < MinMinutes || ttl > MaxMinutes) {
		return 0, Refused("Prazo inválido.")
	}
	scope, source := ConfigScope, "panel"
	var rid, callback any
	if run != 0 {
		if !base.In(method, engine.CodexCommand, engine.CodexFile, engine.ClaudeTool, MessageMethod) || !Active(tx, id, run) {
			return 0, Refused("Execução inválida.")
		}
		scope, source, rid, callback = ToolScope, "provider", run, method
	} else if !CanPropose(job.Str("status")) {
		return 0, Refused("Aguarde o pedido ficar inativo.")
	}
	prev, err := store.Rows(tx, "SELECT id FROM task_authorizations WHERE job_id=? AND scope=? AND status IN ('pending','granted')", id, scope)
	if err != nil {
		return 0, err
	}
	for _, p := range prev {
		aid := store.Int(p["id"])
		if err = store.Exec(tx, "UPDATE task_authorizations SET status='revoked' WHERE id=?", aid); err != nil {
			return 0, err
		}
		if err = Audit(tx, id, aid, "superseded", source); err != nil {
			return 0, err
		}
	}
	now := store.Now()
	res, err := tx.Exec("INSERT INTO task_authorizations(job_id,proposal,scope,status,created,expires_at,actor,source,provider_run_id,provider_method) VALUES(?,?,?,'pending',?,?,?,?,?,?)", id, text, scope, now, now+float64(ttl*60), event.Owner, source, rid, callback)
	if err != nil {
		return 0, err
	}
	aid, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if scope == ConfigScope && job.Str("status") == "done" {
		if err = store.Exec(tx, "UPDATE jobs SET status='needs_review',error='authorization:proposed',updated=? WHERE id=?", now, id); err != nil {
			return 0, err
		}
	}
	if scope == ConfigScope {
		// Store only identifiers and the deadline in the delivery queue.
		// The proposal itself stays in the authenticated review panel.
		if event.BotDM == "" {
			return 0, Refused("DM do proprietário indisponível.")
		}
		until := time.Unix(int64(now)+ttl*60, 0).Format("02/01/2006 15:04:05 MST (-07:00)")
		body := fmt.Sprintf("Configuração do Murilinho · Pedido #%d · Autorização #%d\nConfira a proposta em Detalhes no painel. Válida até %s.\nEnvie apenas um dos comandos nesta DM.\n\nautorizar #%d #%d\n\nnegar #%d #%d", id, aid, until, id, aid, id, aid)
		key := fmt.Sprintf("config:%d", aid)
		entry := Event{"channel": event.BotDM, "kind": "system_notice", "ts": fmt.Sprint(now), "text": "", "config_authorization": aid}
		if err = store.Exec(tx, "INSERT INTO jobs(event_key,event,status,response,created,updated,conversation,kind) VALUES(?,?,'ready',?,?,?,?,'system_notice')", "notice:"+key, base.JSON(entry), body, now, now, "system:"+key); err != nil {
			return 0, err
		}
	}
	return aid, Audit(tx, id, aid, "propose", source)
}

// Decision is the result of an answer of the owner. Config marks a change of
// settings that was granted: its request may go back to the queue.
type Decision struct {
	Text   string
	Config bool
	Job    Event
}

// Decide records an answer.
//
// The owner decides anything. A reader decides only the action that was
// addressed to them, on their own request, while the access lasts.
func Decide(tx *sql.Tx, actor string, id, aid int64, action, source, key string) (Decision, error) {
	job, err := store.One(tx, "SELECT * FROM jobs WHERE id=?", id)
	if err != nil {
		return Decision{}, err
	}
	row, err := store.One(tx, "SELECT * FROM task_authorizations WHERE id=? AND job_id=?", aid, id)
	if err != nil {
		return Decision{}, err
	}
	origin := base.Parse(job.Str("event"))
	if !event.FromOwner(origin) && !(row.Str("scope") == ToolScope && access.Guest(origin)) {
		return Decision{}, Refused("Autoria não confirmada.")
	}
	if actor != event.Owner && (actor == "" || action == "revoke" || row.Str("scope") != ToolScope || row.Str("actor") != actor || origin.Str("user") != actor || !access.Delegated(tx, origin)) {
		return Decision{}, Refused("Só o proprietário decide esta ação.")
	}
	state := map[string]string{"grant": "granted", "deny": "denied", "revoke": "revoked"}[action]
	if state == "" || row.Str("status") != "pending" && !(state == "revoked" && row.Str("status") == "granted") || store.Float(row["expires_at"]) <= store.Now() {
		return Decision{}, Refused("Autorização inválida, decidida ou expirada.")
	}
	if state == "granted" {
		switch row.Str("scope") {
		case ToolScope:
			if !Active(tx, id, store.Int(row["provider_run_id"])) {
				return Decision{}, Refused("Execução encerrada.")
			}
		case ConfigScope:
			if !CanPropose(job.Str("status")) {
				return Decision{}, Refused("Pedido em execução.")
			}
		default:
			return Decision{}, Refused("Escopo desconhecido.")
		}
	}
	var entry any
	if key != "" {
		r, err := tx.Exec("INSERT OR IGNORE INTO authorization_events VALUES(?)", key)
		if err != nil {
			return Decision{}, err
		}
		if n, _ := r.RowsAffected(); n != 1 {
			return Decision{}, Refused("Evento já processado.")
		}
		entry = key
	}
	if err = store.Exec(tx, "UPDATE task_authorizations SET status=?,decided_at=?,actor=?,source=?,decision_event=coalesce(?,decision_event) WHERE id=?", state, store.Now(), actor, source, entry, aid); err != nil {
		return Decision{}, err
	}
	if err = authAuditAs(tx, actor, id, aid, action, source); err != nil {
		return Decision{}, err
	}
	msg := fmt.Sprintf("Autorização #%d do pedido #%d: %s.", aid, id, state)
	return Decision{Text: msg, Config: state == "granted" && row.Str("scope") == ConfigScope, Job: job}, nil
}

// Consume spends the change of settings granted to a request and returns the
// text that tells the engine about it.
func Consume(tx *sql.Tx, jobID, runID int64) (string, error) {
	var raw string
	if err := tx.QueryRow("SELECT event FROM jobs WHERE id=?", jobID).Scan(&raw); err != nil {
		return "", err
	}
	e := base.Parse(raw)
	aid := store.Int(e["_auto_resume_authorization_id"])
	if !event.FromOwner(e) || !Active(tx, jobID, runID) {
		if e.Has("_auto_resume_authorization_id") {
			return "", Refused("Execução inválida.")
		}
		return "", nil
	}
	row, err := store.One(tx, "SELECT id,job_id,scope,proposal,expires_at,actor,source FROM task_authorizations WHERE job_id=? AND scope=? AND status='granted' AND expires_at>? AND (?=0 OR id=?) ORDER BY id DESC LIMIT 1", jobID, ConfigScope, store.Now(), aid, aid)
	if err != nil {
		return "", err
	}
	if e.Has("_auto_resume_authorization_id") && (aid < 1 || len(row) == 0) {
		return "", Refused("Autorização da retomada indisponível.")
	}
	if len(row) == 0 {
		return "", nil
	}
	aid = store.Int(row["id"])
	if err = consumeExact(tx, jobID, runID, aid, ConfigScope); err != nil {
		return "", err
	}
	row["consumed_run_id"] = runID
	return "\nAUTORIZACAO_HUMANA_POR_PEDIDO=" + base.JSON(row) + "\nVale somente para esta proposta, tentativa e prazo. Não supera negativa de ferramenta, provedor, sandbox ou Computer Use nem permite revelar segredos. Confira os efeitos anteriores.\n", nil
}
func consumeExact(tx *sql.Tx, id, run, aid int64, scope string) error {
	if !Active(tx, id, run) {
		return Refused("Execução encerrada.")
	}
	r, err := tx.Exec("UPDATE task_authorizations SET status='consumed',consumed_run_id=? WHERE id=? AND job_id=? AND scope=? AND status='granted' AND expires_at>? AND (scope='murilinho_config' OR provider_run_id=?)", run, aid, id, scope, store.Now(), run)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n != 1 {
		return Refused("Autorização indisponível.")
	}
	if scope == ToolScope {
		// The tool may take minutes to return. Clear only its own wait marker.
		if _, err := tx.Exec("UPDATE job_runs SET stage=?,heartbeat=? WHERE id=? AND job_id=? AND finished IS NULL AND stage=?",
			fmt.Sprintf("Ferramenta autorizada #%d", aid), store.Now(), run, id, approvalStage(aid)); err != nil {
			return err
		}
	}
	return Audit(tx, id, aid, "consume", "controller")
}

func approvalStage(aid int64) string {
	return fmt.Sprintf("Aguardando aprovação #%d", aid)
}
