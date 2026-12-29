package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const appScope = "murilinho_config"
const nativeScope = "provider_command"
const repeatReason = "A mesma causa voltou. Registre a mudança concreta e o estado conferido antes de retomar."

// How long a tool approval waits for the owner, in minutes.
const approvalDefault, approvalMin, approvalMax = 90, 5, 480

var approvalTTLCmd = regexp.MustCompile(`^prazo(?: (status|[0-9]+m?|[0-9]+h(?:[0-9]+m)?))?$`)

func approvalMinutes(tx *sql.Tx) int64 {
	n, err := strconv.ParseInt(getConf(tx, "approval_minutes", ""), 10, 64)
	if err != nil || n < approvalMin || n > approvalMax {
		return approvalDefault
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
func setApprovalTTL(tx *sql.Tx, v string) (string, error) {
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
		if n < approvalMin || n > approvalMax {
			return "Use um prazo de 5 minutos a 8 horas, como prazo 90 ou prazo 1h30m.", nil
		}
		if _, err = tx.Exec("INSERT OR REPLACE INTO config VALUES('approval_minutes',?)", strconv.FormatInt(n, 10)); err != nil {
			return "", err
		}
	}
	return "Prazo das aprovações de ferramenta: " + ttlText(approvalMinutes(tx)) + ". Vale para os próximos pedidos de aprovação.", nil
}

type panelError string

func (e panelError) Error() string { return string(e) }
func panelNow() float64            { return float64(time.Now().UnixNano()) / 1e9 }
func panelRows(tx *sql.Tx, q string, args ...any) ([]Event, error) {
	rows, err := tx.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out := []Event{}
	for rows.Next() {
		values := make([]any, len(names))
		ptr := make([]any, len(names))
		for i := range ptr {
			ptr[i] = &values[i]
		}
		if err = rows.Scan(ptr...); err != nil {
			return nil, err
		}
		v := Event{}
		for i, n := range names {
			v[n] = values[i]
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
func panelOne(tx *sql.Tx, q string, args ...any) (Event, error) {
	a, err := panelRows(tx, q, args...)
	if err != nil || len(a) == 0 {
		return Event{}, err
	}
	return a[0], nil
}
func panelExec(tx *sql.Tx, q string, args ...any) error { _, err := tx.Exec(q, args...); return err }
func panelNum(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case float64:
		if n == float64(int64(n)) {
			return int64(n)
		}
	case int:
		return int64(n)
	}
	return 0
}
func panelFlag(v any) bool { return v == true || panelNum(v) == 1 }
func panelTime(v any) float64 {
	if x, ok := v.(float64); ok {
		return x
	}
	return float64(panelNum(v))
}
func panelIn(s string, a ...string) bool {
	for _, k := range a {
		if s == k {
			return true
		}
	}
	return false
}
func panelJSON(v any) string { b, _ := json.Marshal(v); return string(b) }
func panelDecode(v string) Event {
	var e Event
	if json.Unmarshal([]byte(v), &e) != nil {
		return nil
	}
	return e
}
func panelOwner(e Event) bool {
	return owner != "" && e.str("kind") == "request" && e.str("user") == owner && !e.has("bot_id") && !e.has("bot")
}
func canPropose(s string) bool {
	return panelIn(s, "needs_review", "failed", "uncertain", "done", "pending", "retry_wait", "held_upgrade")
}
func validReview(s string) bool { return panelIn(s, "needs_review", "failed", "uncertain") }

var approvalText = regexp.MustCompile("(?i)^\\s*(autorizar|negar|revogar) #([1-9][0-9]*) #([1-9][0-9]*)\\s*$")
var panelSensitive = regexp.MustCompile(`(?i)(xox[baprs]-|xapp-|sk-[a-z0-9_-]{12,}|(?:AKIA|ASIA)[A-Z0-9]{16}|eyJ[\w-]+\.[\w-]+|(?:bearer|basic)\s+\S|(?:authorization|cookie|x-[a-z0-9-]+-auth|token|secret|credential[s]?|password|passwd|pwd|senha|api[_-]?key|private[_-]?key)["']?\s*[:=]|--[\w-]*(?:auth|token|pass|secret|key)\s|-----BEGIN .*PRIVATE KEY|https?://[^\s"'<>]*[?@#]|\.(?:fill|setValue|paste|typeText|typeCharacters|pressSequentially)\s*\(|\[DADO SENSÍVEL OCULTO\])`)
var panelOpaque = regexp.MustCompile("[a-zA-Z0-9_+/=-]{20,}")
var panelDigit = regexp.MustCompile("[0-9]")
var panelAlpha = regexp.MustCompile("[a-zA-Z]")
var sensitiveCommand = regexp.MustCompile(`(?i)(\.env\b|\.npmrc|\.netrc|auth\.json|\.ssh/|\.aws/credentials|\b(token|app_token|bot_token|credentials|printenv)\b|vault\s+(read|kv|token)|security\s+find-.*password|aws\s+configure\s+get|os\.environ|process\.env|cua\.|getAXState|domSnapshot|\.screenshot\(|getScreenshot|emitImage|emitAudio)`)

func panelUnsafe(s string) bool {
	if panelSensitive.MatchString(s) {
		return true
	}
	for _, x := range panelOpaque.FindAllString(s, -1) {
		if len(x) >= 48 || panelDigit.MatchString(x) && panelAlpha.MatchString(x) {
			return true
		}
	}
	return false
}
func panelClean(s string, n int) string {
	if panelUnsafe(s) {
		return "[Detalhe omitido por possível credencial.]"
	}
	v := []rune(s)
	if len(v) > n {
		v = v[:n]
	}
	return string(v)
}
func authAudit(tx *sql.Tx, id, aid int64, action, source string) error {
	return authAuditAs(tx, owner, id, aid, action, source)
}
func authAuditAs(tx *sql.Tx, actor string, id, aid int64, action, source string) error {
	if err := panelExec(tx, "INSERT INTO authorization_versions VALUES(?,1) ON CONFLICT(job_id) DO UPDATE SET version=version+1", id); err != nil {
		return err
	}
	return panelExec(tx, "INSERT INTO authorization_audit(job_id,authorization_id,at,action,actor,source) VALUES(?,?,?,?,?,?)", id, aid, panelNow(), action, actor, source)
}
func activeGrant(tx *sql.Tx, id, run int64) bool {
	var v int
	return run > 0 && tx.QueryRow("SELECT 1 FROM jobs j JOIN job_runs r ON r.job_id=j.id WHERE j.id=? AND j.status='running' AND r.id=? AND r.finished IS NULL", id, run).Scan(&v) == nil
}
func proposeGrant(tx *sql.Tx, id int64, text string, ttl, run int64, method string) (int64, error) {
	job, err := panelOne(tx, "SELECT event,status FROM jobs WHERE id=?", id)
	if err != nil {
		return 0, err
	}
	// A delegated request only ever proposes actions of its own execution.
	if e := panelDecode(job.str("event")); !panelOwner(e) && !(run != 0 && delegated(tx, e)) {
		return 0, panelError("Autoria do pedido não confirmada.")
	}
	text = strings.TrimSpace(text)
	n := utf8.RuneCountInString(text)
	if n < 10 || run == 0 && (n > 1000 || panelUnsafe(text)) || n > nativeLimit {
		return 0, panelError("Use uma proposta de 10 a 1000 caracteres sem credenciais.")
	}
	// Panel proposals keep the fixed choices. Tool approvals use the owner's setting.
	if run == 0 && ttl != 5 && ttl != 15 && ttl != 30 && ttl != 60 || run != 0 && (ttl < approvalMin || ttl > approvalMax) {
		return 0, panelError("Prazo inválido.")
	}
	scope, source := appScope, "panel"
	var rid, callback any
	if run != 0 {
		if !panelIn(method, codexCommand, codexFile, claudeTool, messageMethod) || !activeGrant(tx, id, run) {
			return 0, panelError("Execução inválida.")
		}
		scope, source, rid, callback = nativeScope, "provider", run, method
	} else if !canPropose(job.str("status")) {
		return 0, panelError("Aguarde o pedido ficar inativo.")
	}
	prev, err := panelRows(tx, "SELECT id FROM task_authorizations WHERE job_id=? AND scope=? AND status IN ('pending','granted')", id, scope)
	if err != nil {
		return 0, err
	}
	for _, p := range prev {
		aid := panelNum(p["id"])
		if err = panelExec(tx, "UPDATE task_authorizations SET status='revoked' WHERE id=?", aid); err != nil {
			return 0, err
		}
		if err = authAudit(tx, id, aid, "superseded", source); err != nil {
			return 0, err
		}
	}
	now := panelNow()
	res, err := tx.Exec("INSERT INTO task_authorizations(job_id,proposal,scope,status,created,expires_at,actor,source,provider_run_id,provider_method) VALUES(?,?,?,'pending',?,?,?,?,?,?)", id, text, scope, now, now+float64(ttl*60), owner, source, rid, callback)
	if err != nil {
		return 0, err
	}
	aid, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if scope == appScope && job.str("status") == "done" {
		if err = panelExec(tx, "UPDATE jobs SET status='needs_review',error='authorization:proposed',updated=? WHERE id=?", now, id); err != nil {
			return 0, err
		}
	}
	if scope == appScope {
		// Store only identifiers and the deadline in the delivery queue.
		// The proposal itself stays in the authenticated review panel.
		if botDM == "" {
			return 0, panelError("DM do proprietário indisponível.")
		}
		until := time.Unix(int64(now)+ttl*60, 0).Format("02/01/2006 15:04:05 MST (-07:00)")
		body := fmt.Sprintf("Configuração do Murilinho · Pedido #%d · Autorização #%d\nConfira a proposta em Detalhes no painel. Válida até %s.\nEnvie apenas um dos comandos nesta DM.\n\nautorizar #%d #%d\n\nnegar #%d #%d", id, aid, until, id, aid, id, aid)
		key := fmt.Sprintf("config:%d", aid)
		event := Event{"channel": botDM, "kind": "system_notice", "ts": fmt.Sprint(now), "text": "", "config_authorization": aid}
		if err = panelExec(tx, "INSERT INTO jobs(event_key,event,status,response,created,updated,conversation,kind) VALUES(?,?,'ready',?,?,?,?,'system_notice')", "notice:"+key, panelJSON(event), body, now, now, "system:"+key); err != nil {
			return 0, err
		}
	}
	return aid, authAudit(tx, id, aid, "propose", source)
}
func decideGrant(tx *sql.Tx, id, aid int64, action, source, key string) (string, error) {
	return decideGrantAs(tx, owner, id, aid, action, source, key)
}

// The owner decides anything. A reader decides only the action that was
// addressed to them, on their own request, while the access lasts.
func decideGrantAs(tx *sql.Tx, actor string, id, aid int64, action, source, key string) (string, error) {
	job, err := panelOne(tx, "SELECT * FROM jobs WHERE id=?", id)
	if err != nil {
		return "", err
	}
	row, err := panelOne(tx, "SELECT * FROM task_authorizations WHERE id=? AND job_id=?", aid, id)
	if err != nil {
		return "", err
	}
	origin := panelDecode(job.str("event"))
	if !panelOwner(origin) && !(row.str("scope") == nativeScope && guestEvent(origin)) {
		return "", panelError("Autoria não confirmada.")
	}
	if actor != owner && (actor == "" || action == "revoke" || row.str("scope") != nativeScope || row.str("actor") != actor || origin.str("user") != actor || !delegated(tx, origin)) {
		return "", panelError("Só o proprietário decide esta ação.")
	}
	state := map[string]string{"grant": "granted", "deny": "denied", "revoke": "revoked"}[action]
	if state == "" || row.str("status") != "pending" && !(state == "revoked" && row.str("status") == "granted") || panelTime(row["expires_at"]) <= panelNow() {
		return "", panelError("Autorização inválida, decidida ou expirada.")
	}
	if state == "granted" {
		switch row.str("scope") {
		case nativeScope:
			if !activeGrant(tx, id, panelNum(row["provider_run_id"])) {
				return "", panelError("Execução encerrada.")
			}
		case appScope:
			if !canPropose(job.str("status")) {
				return "", panelError("Pedido em execução.")
			}
		default:
			return "", panelError("Escopo desconhecido.")
		}
	}
	var event any
	if key != "" {
		r, err := tx.Exec("INSERT OR IGNORE INTO authorization_events VALUES(?)", key)
		if err != nil {
			return "", err
		}
		if n, _ := r.RowsAffected(); n != 1 {
			return "", panelError("Evento já processado.")
		}
		event = key
	}
	if err = panelExec(tx, "UPDATE task_authorizations SET status=?,decided_at=?,actor=?,source=?,decision_event=coalesce(?,decision_event) WHERE id=?", state, panelNow(), actor, source, event, aid); err != nil {
		return "", err
	}
	if err = authAuditAs(tx, actor, id, aid, action, source); err != nil {
		return "", err
	}
	msg := fmt.Sprintf("Autorização #%d do pedido #%d: %s.", aid, id, state)
	if state == "granted" && row.str("scope") == appScope {
		note, err := autoResume(tx, job, aid)
		return msg + " " + note, err
	}
	return msg, nil
}
func slackDecision(tx *sql.Tx, e Event, eventKey string) (string, error) {
	m := approvalText.FindStringSubmatch(e.str("text"))
	if m == nil {
		return "", nil
	}
	if !panelOwner(e) || !ownerHome(e.str("channel")) || e.has("files") || e.has("attachments") || e.has("subtype") || e.has("edited") || eventKey == "" {
		return "Autorização recusada. Use uma mensagem própria, nova, na DM do bot ou no canal de trabalho, sem anexos.", nil
	}
	id, x := strconv.ParseInt(m[2], 10, 64)
	aid, y := strconv.ParseInt(m[3], 10, 64)
	if x != nil || y != nil {
		return "Identificador inválido.", nil
	}
	action := map[string]string{"autorizar": "grant", "negar": "deny", "revogar": "revoke"}[strings.ToLower(m[1])]
	msg, err := decideGrant(tx, id, aid, action, "slack", eventKey)
	var p panelError
	if errors.As(err, &p) {
		return p.Error(), nil
	}
	return msg, err
}
func consumeGrant(tx *sql.Tx, jobID, runID int64) (string, error) {
	var raw string
	if err := tx.QueryRow("SELECT event FROM jobs WHERE id=?", jobID).Scan(&raw); err != nil {
		return "", err
	}
	e := panelDecode(raw)
	aid := panelNum(e["_auto_resume_authorization_id"])
	if !panelOwner(e) || !activeGrant(tx, jobID, runID) {
		if e.has("_auto_resume_authorization_id") {
			return "", panelError("Execução inválida.")
		}
		return "", nil
	}
	row, err := panelOne(tx, "SELECT id,job_id,scope,proposal,expires_at,actor,source FROM task_authorizations WHERE job_id=? AND scope=? AND status='granted' AND expires_at>? AND (?=0 OR id=?) ORDER BY id DESC LIMIT 1", jobID, appScope, panelNow(), aid, aid)
	if err != nil {
		return "", err
	}
	if e.has("_auto_resume_authorization_id") && (aid < 1 || len(row) == 0) {
		return "", panelError("Autorização da retomada indisponível.")
	}
	if len(row) == 0 {
		return "", nil
	}
	aid = panelNum(row["id"])
	if err = consumeExact(tx, jobID, runID, aid, appScope); err != nil {
		return "", err
	}
	row["consumed_run_id"] = runID
	return "\nAUTORIZACAO_HUMANA_POR_PEDIDO=" + panelJSON(row) + "\nVale somente para esta proposta, tentativa e prazo. Não supera negativa de ferramenta, provedor, sandbox ou Computer Use nem permite revelar segredos. Confira os efeitos anteriores.\n", nil
}
func consumeExact(tx *sql.Tx, id, run, aid int64, scope string) error {
	if !activeGrant(tx, id, run) {
		return panelError("Execução encerrada.")
	}
	r, err := tx.Exec("UPDATE task_authorizations SET status='consumed',consumed_run_id=? WHERE id=? AND job_id=? AND scope=? AND status='granted' AND expires_at>? AND (scope='murilinho_config' OR provider_run_id=?)", run, aid, id, scope, panelNow(), run)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n != 1 {
		return panelError("Autorização indisponível.")
	}
	if scope == nativeScope {
		// The tool may take minutes to return. Clear only its own wait marker.
		if _, err := tx.Exec("UPDATE job_runs SET stage=?,heartbeat=? WHERE id=? AND job_id=? AND finished IS NULL AND stage=?",
			fmt.Sprintf("Ferramenta autorizada #%d", aid), panelNow(), run, id, approvalStage(aid)); err != nil {
			return err
		}
	}
	return authAudit(tx, id, aid, "consume", "controller")
}

func approvalStage(aid int64) string {
	return fmt.Sprintf("Aguardando aprovação #%d", aid)
}

func nativeApproval(ctx context.Context, db *sql.DB, jobID, runID int64, method string, params Event) bool {
	label, proposal := nativeDetails(method, params)
	if ctx.Err() != nil || label == "" {
		return false
	}
	tx, err := db.Begin()
	if err != nil {
		return false
	}
	defer tx.Rollback()
	ttl := approvalMinutes(tx)
	aid, err := proposeGrant(tx, jobID, proposal, ttl, runID, method)
	if err != nil {
		return false
	}
	now := panelNow()
	key := fmt.Sprintf("approval:%d", aid)
	var rawOrigin string
	if err = tx.QueryRow("SELECT event FROM jobs WHERE id=?", jobID).Scan(&rawOrigin); err != nil {
		return false
	}
	origin := panelDecode(rawOrigin)
	place, thread := approvalPlace(origin)
	view := approvalView(label, proposal, origin.str("text"), jobID, aid, ttl)
	notice := Event{"channel": place, "thread_ts": thread, "kind": "system_notice", "ts": fmt.Sprint(now), "text": "", "approval_id": aid, "approval_job": jobID, "_tidy": true}
	if place == origin.str("channel") {
		// Inside its own thread the request is already on screen.
		delete(view, "request")
	}
	view["ping"] = owner
	held, asked := params["_held"].([]string)
	if asked && panelOwner(origin) {
		view["info"] = heldNote(held)
		notice["approval_held"] = map[bool]string{true: "cluster", false: "fixed"}[onlyCluster(held)]
	}
	if method == messageMethod {
		notice["approval_target"] = messageMention(params)
	}
	if !panelOwner(origin) {
		who := origin.str("user")
		notice["approval_guest"] = true
		if builds(tx, origin) {
			view["lead"] = "Pedido de <@" + who + ">, que tem acesso para implementar. Esta ação fica com você."
			if len(held) > 0 {
				view["info"] = "Por que pergunta: " + strings.Join(held, "; ") + "."
			}
		} else if params["_private"] != true && readerMayApprove(method, params) {
			// The reader answers where they asked. The owner can still decide in the DM.
			notice["channel"], notice["thread_ts"], notice["approver"] = origin.str("channel"), origin.thread(), who
			delete(view, "ping")
			view["lead"] = "<@" + who + ">, preciso da sua aprovação. Seu acesso é de leitura: libere só se for consulta."
			if panelExec(tx, "UPDATE task_authorizations SET actor=? WHERE id=?", who, aid) != nil {
				return false
			}
		} else {
			view["lead"] = "Pedido de <@" + who + ">, que tem acesso de leitura. Esta ação não parece consulta, por isso veio para você."
		}
	}
	notice["approval_view"] = view
	if panelExec(tx, "INSERT INTO jobs(event_key,event,status,response,created,updated,conversation,kind) VALUES(?,?,'ready',?,?,?,?,'system_notice')", "notice:"+key, panelJSON(notice), viewText(view), now, now, "system:"+key) != nil || tx.Commit() != nil {
		return false
	}
	defer func() {
		tx, err := db.Begin()
		if err != nil {
			return
		}
		defer tx.Rollback()
		r, err := tx.Exec("UPDATE task_authorizations SET status='expired' WHERE id=? AND provider_run_id=? AND status IN ('pending','granted')", aid, runID)
		if err != nil {
			return
		}
		if n, _ := r.RowsAffected(); n == 1 && authAudit(tx, jobID, aid, "expire", "controller") == nil {
			tx.Commit()
		}
	}()
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	next := time.Time{}
	for {
		select {
		case <-ctx.Done():
			return false
		case t := <-tick.C:
			if t.After(next) {
				if _, err := db.Exec("UPDATE job_runs SET heartbeat=?,stage=? WHERE id=? AND finished IS NULL", panelNow(), approvalStage(aid), runID); err != nil {
					return false
				}
				next = t.Add(3 * time.Second)
			}
			var status string
			var expires float64
			if db.QueryRow("SELECT status,expires_at FROM task_authorizations WHERE id=?", aid).Scan(&status, &expires) != nil || expires <= panelNow() {
				return false
			}
			if status == "pending" {
				continue
			}
			if status != "granted" {
				return false
			}
			tx, err := db.Begin()
			if err != nil {
				return false
			}
			defer tx.Rollback()
			return ctx.Err() == nil && consumeExact(tx, jobID, runID, aid, nativeScope) == nil && tx.Commit() == nil && ctx.Err() == nil
		}
	}
}
