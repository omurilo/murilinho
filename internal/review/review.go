// Package review keeps the requests that stopped before the end: why each one
// stopped, what has to be checked and how it goes back to the queue. Resuming
// never approves an action: what asked before asks again.
package review

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"unicode/utf8"

	"murilinho/internal/approval"
	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/rules"
	"murilinho/internal/store"
)

// Event is a stored object: a request, a message or a decision of the panel.
type Event = base.Object

func audit(tx *sql.Tx, id int64, action, evidence string) error {
	return store.Exec(tx, "INSERT INTO review_guard_audit(job_id,generation,action,at,evidence) VALUES(?,coalesce((SELECT generation FROM review_guard WHERE job_id=?),0),?,?,?)", id, id, action, store.Now(), evidence)
}

// Record notes why a run stopped. The same cause after a resume blocks the next
// one until the owner says what changed.
func Record(tx *sql.Tx, jobID, runID int64, cause string) error {
	if cause == "reconciled" || cause == "review_resume" {
		return nil
	}
	cause = rules.Clean(cause, 1000)
	g, err := store.One(tx, "SELECT armed_cause,last_run FROM review_guard WHERE job_id=?", jobID)
	if err != nil {
		return err
	}
	if runID != 0 && store.Int(g["last_run"]) == runID {
		return nil
	}
	action := "failure"
	// Running out of time twice is not a repeated failure.
	blocked := cause != "" && cause != CauseLapsed && cause != CauseTime && cause == g.Str("armed_cause")
	if blocked {
		action = "repeat_blocked"
	}
	err = store.Exec(tx, `INSERT INTO review_guard(job_id,generation,cause,repeat_blocked,last_run) VALUES(?,1,?,?,?)
 ON CONFLICT(job_id) DO UPDATE SET generation=generation+1,cause=excluded.cause,repeat_blocked=excluded.repeat_blocked,last_run=excluded.last_run,evidence=NULL`, jobID, cause, blocked, runID)
	if err != nil {
		return err
	}
	return audit(tx, jobID, action, "")
}

// Guard says whether the same cause came back.
func Guard(tx *sql.Tx, id int64) (Event, error) {
	g, err := store.One(tx, "SELECT generation,cause,repeat_blocked FROM review_guard WHERE job_id=?", id)
	if err != nil {
		return nil, err
	}
	blocked := store.Flag(g["repeat_blocked"])
	g["repeat_blocked"] = blocked
	g["evidence_required"] = blocked
	g["message"] = ""
	if blocked {
		g["message"] = repeatReason
	}
	return g, nil
}

// Check says why a request cannot continue, or "". auto is a resume that nobody
// is looking at, so it asks for more.
func Check(tx *sql.Tx, job Event, auto bool) (string, error) {
	id := store.Int(job["id"])
	if !Open(job.Str("status")) {
		return "Confira o estado do pedido em Detalhes.", nil
	}
	info, err := store.One(tx, `SELECT
 EXISTS(SELECT 1 FROM job_leases WHERE job_id=?1 AND expires_at>?2) reserved,
 EXISTS(SELECT 1 FROM steering_messages WHERE source_job_id=?1) steering,
 EXISTS(SELECT 1 FROM job_runs WHERE job_id=?1 AND tool_seen=1) effects,
 EXISTS(SELECT 1 FROM job_runs WHERE job_id=?1 AND session_id!='') checkpoint,
 EXISTS(SELECT 1 FROM job_runs WHERE job_id=?1 AND finished IS NULL) unfinished,
 EXISTS(SELECT 1 FROM jobs WHERE conversation=?3 AND status='running') concurrent,
 EXISTS(SELECT 1 FROM history_acceptance WHERE job_id=?1) accepted,
 EXISTS(SELECT 1 FROM execution_steps WHERE job_id=?1) steps,
 EXISTS(SELECT 1 FROM execution_steps WHERE job_id=?1 AND may_mutate=1 AND verified_at IS NULL) unchecked,
 (SELECT mode FROM job_reviews WHERE job_id=?1) mode,
 (SELECT last_error FROM job_reviews WHERE job_id=?1) last_error,
 (SELECT repeat_blocked FROM review_guard WHERE job_id=?1) blocked,
 (SELECT cause FROM review_guard WHERE job_id=?1) cause`, id, store.Now(), job["conversation"])
	if err != nil {
		return "", err
	}
	flag := func(k string) bool { return store.Flag(info[k]) }
	switch {
	case flag("blocked"):
		return repeatReason, nil
	case flag("reserved"):
		return "Aguarde a liberação da reserva do pedido.", nil
	case flag("steering"):
		return "Confira o pedido original da correção.", nil
	case flag("effects") && !flag("checkpoint"):
		return "Confira os efeitos sem checkpoint antes de continuar.", nil
	case !auto:
		return "", nil
	}
	for _, s := range []string{job.Str("error"), info.Str("last_error"), info.Str("cause")} {
		for _, p := range []string{"tool_permission:", "approval:", "provider:", "transport:"} {
			if strings.HasPrefix(s, p) {
				return "Resolva o bloqueio pelo fluxo original da ferramenta ou provedor.", nil
			}
		}
	}
	switch {
	case job["parent_id"] != nil || flag("unfinished") || flag("concurrent"):
		return "Confira a execução concorrente ou o pedido principal.", nil
	case job.Str("status") == "uncertain" || info.Str("mode") == "reconcile":
		return "Confira a entrega ou os efeitos incertos.", nil
	case !flag("accepted"):
		return "Confirme o aceite do histórico em Detalhes.", nil
	case flag("effects") && !flag("steps") || flag("unchecked"):
		return "Confira as etapas anteriores em Detalhes.", nil
	}
	return "", nil
}

// Enqueue puts a stopped request back in the queue.
func Enqueue(tx *sql.Tx, job Event, aid int64, mode string) error {
	id := store.Int(job["id"])
	e := base.Parse(job.Str("event"))
	if e == nil {
		return approval.Refused("Evento inválido.")
	}
	e["_review_resume"] = true
	delete(e, "_auto_resume_authorization_id")
	if aid > 0 {
		e["_auto_resume_authorization_id"] = aid
	}
	if mode == "resume" {
		if err := store.Exec(tx, `INSERT INTO review_guard(job_id,cause,armed_cause) VALUES(?,?,?) ON CONFLICT(job_id) DO UPDATE SET armed_cause=coalesce(nullif(cause,''),excluded.armed_cause),evidence=NULL`, id, job["error"], job["error"]); err != nil {
			return err
		}
		if err := audit(tx, id, "resume", ""); err != nil {
			return err
		}
	}
	if err := store.Exec(tx, `INSERT INTO job_reviews(job_id,mode,version) VALUES(?,?,?) ON CONFLICT(job_id) DO UPDATE SET mode=excluded.mode,version=version+excluded.version`, id, mode, aid > 0); err != nil {
		return err
	}
	res, err := tx.Exec("UPDATE jobs SET status='pending',error='review_resume',event=?,not_before=0,updated=? WHERE id=? AND status=?", base.JSON(e), store.Now(), id, job["status"])
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return fmt.Errorf("revisão concorrente")
	}
	return nil
}

// Auto resumes a request after a change of settings was granted, if it can.
func Auto(tx *sql.Tx, job Event, aid int64) (string, error) {
	why, err := Check(tx, job, true)
	if err != nil {
		return "", err
	}
	action, msg := "auto_resume", "Continuação enfileirada no mesmo pedido."
	if why != "" {
		action = "auto_resume_blocked"
		msg = "Retomada automática pendente. " + why
	} else if err = Enqueue(tx, job, aid, "resume"); err != nil {
		return "", err
	}
	return msg, audit(tx, store.Int(job["id"]), action, fmt.Sprintf("Autorização #%d. %s", aid, msg))
}
func resolve(tx *sql.Tx, id int64, p Event) (string, error) {
	g, err := Guard(tx, id)
	if err != nil {
		return "", err
	}
	if g["repeat_blocked"] != true {
		return "", approval.Refused("Não há bloqueio repetido.")
	}
	input, _ := p["resolution_evidence"].(map[string]any)
	safe := Event{}
	normalize := func(e Event) string {
		return strings.ToLower(strings.Join(strings.Fields(e.Str("change")), " ") + "\n" + strings.Join(strings.Fields(e.Str("observed")), " "))
	}
	for _, k := range []string{"change", "observed"} {
		s := strings.TrimSpace(Event(input).Str(k))
		if n := utf8.RuneCountInString(s); n < 12 || n > 1000 || rules.LooksSecret(s) {
			return "", approval.Refused("Use 12 a 1000 caracteres sem credenciais em cada campo.")
		}
		safe[k] = s
	}
	previous, err := store.Rows(tx, "SELECT evidence FROM review_guard_audit WHERE job_id=? AND action='resolution'", id)
	if err != nil {
		return "", err
	}
	for _, v := range previous {
		if normalize(base.Parse(v.Str("evidence"))) == normalize(safe) {
			return "", approval.Refused("Evidência já usada.")
		}
	}
	notes := base.JSON(safe)
	if err = store.Exec(tx, "UPDATE review_guard SET repeat_blocked=0,evidence=? WHERE job_id=?", notes, id); err != nil {
		return "", err
	}
	return notes, audit(tx, id, "resolution", notes)
}

// SameVersion compares the version the panel was showing with the current one.
func SameVersion(p Event, key string, want int64) bool {
	switch n := p[key].(type) {
	case float64:
		return n == float64(want)
	case int64:
		return n == want
	case int:
		return int64(n) == want
	}
	return false
}

// VerifyOwner confirms who wrote an old request.
//
// Older watcher events omitted user. Only a fresh, exact Slack lookup may
// establish ownership. Never infer it from kind=request or a forwarded message.
func VerifyOwner(ctx context.Context, db *sql.DB, id int64, call func(context.Context, string, map[string]any) (Event, error)) error {
	var raw string
	if err := db.QueryRow("SELECT event FROM jobs WHERE id=?", id).Scan(&raw); err != nil {
		return err
	}
	e := base.Parse(raw)
	if event.FromOwner(e) {
		return nil
	}
	if e.Str("kind") != "request" || e["user"] != nil || e.Has("bot_id") || e.Has("bot") || e.Str("channel") == "" || e.Str("ts") == "" {
		return approval.Refused("Autoria não confirmada.")
	}
	ts := e.Str("ts")
	reply, err := call(ctx, "conversations.replies", map[string]any{"channel": e.Str("channel"), "ts": event.Thread(e), "latest": ts, "oldest": ts, "limit": 1, "inclusive": true})
	if err != nil || reply["ok"] != true {
		return approval.Refused("Não foi possível verificar a autoria no Slack.")
	}
	for _, m := range base.Items(reply["messages"]) {
		if m.Str("ts") != ts || m.Str("user") != event.Owner || m.Has("bot_id") || m.Has("bot") || !base.In(m.Str("subtype"), "", "file_share", "thread_broadcast") {
			continue
		}
		e["user"] = event.Owner
		e["_authorization_identity_verified_at"] = store.Now()
		return store.Tx(db, func(tx *sql.Tx) error {
			result, err := tx.Exec("UPDATE jobs SET event=? WHERE id=? AND event=?", base.JSON(e), id, raw)
			if err != nil {
				return err
			}
			if n, _ := result.RowsAffected(); n != 1 {
				return approval.Refused("Pedido alterado durante a verificação.")
			}
			return store.Exec(tx, "INSERT INTO review_audit(job_id,at,action,notes) VALUES(?,?,'identity_verified','Autoria confirmada no Slack pela mensagem exata.')", id, store.Now())
		})
	}
	return approval.Refused("A mensagem original não confirmou a autoria.")
}

// Change applies what the owner decided in the panel about a stopped request.
func Change(tx *sql.Tx, job, p, preview Event) error {
	id := store.Int(job["id"])
	action := p.Str("action")
	if !Open(job.Str("status")) || !base.In(action, "resume", "reconcile", "save", "complete", "validate_context", "record_resolution") {
		return approval.Refused("Estado ou ação inválida.")
	}
	if preview != nil && preview["event"] != job["event"] {
		return approval.Refused("Contexto alterado durante a validação.")
	}
	review, err := store.One(tx, "SELECT * FROM job_reviews WHERE job_id=?", id)
	if err != nil {
		return err
	}
	if !SameVersion(p, "version", store.Int(review["version"])) {
		return approval.Refused("Revisão alterada. Atualize o pedido.")
	}
	notes := p.Str("notes")
	if utf8.RuneCountInString(notes) > 2000 || rules.LooksSecret(notes) {
		return approval.Refused("Remova credenciais ou reduza a observação.")
	}
	permission := p["tool_permission_confirmed"] == true
	if base.In(action, "validate_context", "resume", "reconcile") && strings.HasPrefix(job.Str("error"), "tool_permission:") && !permission {
		return approval.Refused("Autorize o aplicativo pelo fluxo original.")
	}
	if base.In(action, "resume", "reconcile", "complete", "record_resolution") {
		var used int
		if err = tx.QueryRow("SELECT count(*) FROM job_leases WHERE job_id=? AND expires_at>?", id, store.Now()).Scan(&used); err != nil {
			return err
		}
		if used != 0 {
			return approval.Refused("Pedido reservado.")
		}
	}
	if err = store.Exec(tx, "INSERT OR IGNORE INTO job_reviews(job_id) VALUES(?)", id); err != nil {
		return err
	}
	if action == "record_resolution" {
		notes, err = resolve(tx, id, p)
		if err != nil {
			return err
		}
		if err = store.Exec(tx, "UPDATE job_reviews SET version=version+1 WHERE job_id=?", id); err != nil {
			return err
		}
	} else {
		if err = store.Exec(tx, "UPDATE job_reviews SET notes=?,reviewed_at=?,tool_permission_confirmed=?,version=version+1 WHERE job_id=?", notes, store.Now(), permission, id); err != nil {
			return err
		}
		if p["reviewed"] == true {
			if err = store.Exec(tx, "INSERT OR REPLACE INTO history_acceptance VALUES(?,?)", id, store.Now()); err != nil {
				return err
			}
		}
		steps, ok := p["verified_steps"].([]any)
		if !ok && p["verified_steps"] != nil {
			return approval.Refused("Etapas inválidas.")
		}
		for _, v := range steps {
			r, err := tx.Exec("UPDATE execution_steps SET verified_at=?,verified_note=? WHERE id=? AND job_id=?", store.Now(), notes, store.Int(v), id)
			if err != nil {
				return err
			}
			if n, _ := r.RowsAffected(); n != 1 {
				return approval.Refused("Etapa não pertence ao pedido.")
			}
		}
	}
	switch action {
	case "complete":
		if err = store.Exec(tx, "UPDATE job_reviews SET result=?,last_error=coalesce(last_error,?) WHERE job_id=?", "Concluído manualmente. "+notes, job["error"], id); err != nil {
			return err
		}
		err = store.Exec(tx, "UPDATE jobs SET status='done',error=NULL,updated=? WHERE id=?", store.Now(), id)
	case "validate_context":
		if preview == nil {
			return approval.Refused("Contexto não validado.")
		}
		g, x := Guard(tx, id)
		if x != nil {
			return x
		}
		if strings.HasPrefix(g.Str("cause"), "context:") {
			if err = store.Exec(tx, "UPDATE review_guard SET repeat_blocked=0 WHERE job_id=?", id); err != nil {
				return err
			}
			if err = audit(tx, id, "context_validated", ""); err != nil {
				return err
			}
		}
		err = store.Exec(tx, "UPDATE job_reviews SET context_access=?,context_checked_at=? WHERE job_id=?", preview.Str("access"), store.Now(), id)
	case "resume":
		reason, x := Check(tx, job, false)
		if x != nil {
			return x
		}
		if reason != "" {
			return approval.Refused(reason)
		}
		var pending int
		if err = tx.QueryRow("SELECT count(*) FROM execution_steps WHERE job_id=? AND may_mutate=1 AND status='completed' AND verified_at IS NULL", id).Scan(&pending); err != nil {
			return err
		}
		if pending != 0 || p["reviewed"] != true {
			return approval.Refused("Confirme o histórico e os efeitos antes de retomar.")
		}
		err = Enqueue(tx, job, 0, "resume")
	case "reconcile":
		var steering int
		if err = tx.QueryRow("SELECT count(*) FROM steering_messages WHERE source_job_id=?", id).Scan(&steering); err != nil {
			return err
		}
		if steering > 0 {
			return approval.Refused("Confira o pedido principal.")
		}
		err = Enqueue(tx, job, 0, "reconcile")
	}
	if err != nil {
		return err
	}
	return store.Exec(tx, "INSERT INTO review_audit(job_id,at,action,notes) VALUES(?,?,?,?)", id, store.Now(), action, notes)
}

const repeatReason = "A mesma causa voltou. Registre a mudança concreta e o estado conferido antes de retomar."

// Open reports a request that waits for review.
func Open(s string) bool { return base.In(s, "needs_review", "failed", "uncertain") }

// Decide records an answer of the owner and, when it grants a change of
// settings, puts the request back in the queue if nothing else is missing.
func Decide(tx *sql.Tx, actor string, id, aid int64, action, source, key string) (string, error) {
	d, err := approval.Decide(tx, actor, id, aid, action, source, key)
	if err != nil || !d.Config {
		return d.Text, err
	}
	note, err := Auto(tx, d.Job, aid)
	return d.Text + " " + note, err
}
