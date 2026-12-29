package main

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"unicode/utf8"
)

func guardAudit(tx *sql.Tx, id int64, action, evidence string) error {
	return panelExec(tx, "INSERT INTO review_guard_audit(job_id,generation,action,at,evidence) VALUES(?,coalesce((SELECT generation FROM review_guard WHERE job_id=?),0),?,?,?)", id, id, action, panelNow(), evidence)
}
func recordGuardFailure(tx *sql.Tx, jobID, runID int64, cause string) error {
	if cause == "reconciled" || cause == "review_resume" {
		return nil
	}
	cause = panelClean(cause, 1000)
	g, err := panelOne(tx, "SELECT armed_cause,last_run FROM review_guard WHERE job_id=?", jobID)
	if err != nil {
		return err
	}
	if runID != 0 && panelNum(g["last_run"]) == runID {
		return nil
	}
	action := "failure"
	// Running out of time twice is not a repeated failure.
	blocked := cause != "" && cause != causeLapsed && cause != causeTime && cause == g.str("armed_cause")
	if blocked {
		action = "repeat_blocked"
	}
	err = panelExec(tx, `INSERT INTO review_guard(job_id,generation,cause,repeat_blocked,last_run) VALUES(?,1,?,?,?)
 ON CONFLICT(job_id) DO UPDATE SET generation=generation+1,cause=excluded.cause,repeat_blocked=excluded.repeat_blocked,last_run=excluded.last_run,evidence=NULL`, jobID, cause, blocked, runID)
	if err != nil {
		return err
	}
	return guardAudit(tx, jobID, action, "")
}
func guardInfo(tx *sql.Tx, id int64) (Event, error) {
	g, err := panelOne(tx, "SELECT generation,cause,repeat_blocked FROM review_guard WHERE job_id=?", id)
	if err != nil {
		return nil, err
	}
	blocked := panelFlag(g["repeat_blocked"])
	g["repeat_blocked"] = blocked
	g["evidence_required"] = blocked
	g["message"] = ""
	if blocked {
		g["message"] = repeatReason
	}
	return g, nil
}
func resumeChecks(tx *sql.Tx, job Event, auto bool) (string, error) {
	id := panelNum(job["id"])
	if !validReview(job.str("status")) {
		return "Confira o estado do pedido em Detalhes.", nil
	}
	info, err := panelOne(tx, `SELECT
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
 (SELECT cause FROM review_guard WHERE job_id=?1) cause`, id, panelNow(), job["conversation"])
	if err != nil {
		return "", err
	}
	flag := func(k string) bool { return panelFlag(info[k]) }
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
	for _, s := range []string{job.str("error"), info.str("last_error"), info.str("cause")} {
		for _, p := range []string{"tool_permission:", "approval:", "provider:", "transport:"} {
			if strings.HasPrefix(s, p) {
				return "Resolva o bloqueio pelo fluxo original da ferramenta ou provedor.", nil
			}
		}
	}
	switch {
	case job["parent_id"] != nil || flag("unfinished") || flag("concurrent"):
		return "Confira a execução concorrente ou o pedido principal.", nil
	case job.str("status") == "uncertain" || info.str("mode") == "reconcile":
		return "Confira a entrega ou os efeitos incertos.", nil
	case !flag("accepted"):
		return "Confirme o aceite do histórico em Detalhes.", nil
	case flag("effects") && !flag("steps") || flag("unchecked"):
		return "Confira as etapas anteriores em Detalhes.", nil
	}
	return "", nil
}
func enqueueReview(tx *sql.Tx, job Event, aid int64, mode string) error {
	id := panelNum(job["id"])
	e := panelDecode(job.str("event"))
	if e == nil {
		return panelError("Evento inválido.")
	}
	e["_review_resume"] = true
	delete(e, "_auto_resume_authorization_id")
	if aid > 0 {
		e["_auto_resume_authorization_id"] = aid
	}
	if mode == "resume" {
		if err := panelExec(tx, `INSERT INTO review_guard(job_id,cause,armed_cause) VALUES(?,?,?) ON CONFLICT(job_id) DO UPDATE SET armed_cause=coalesce(nullif(cause,''),excluded.armed_cause),evidence=NULL`, id, job["error"], job["error"]); err != nil {
			return err
		}
		if err := guardAudit(tx, id, "resume", ""); err != nil {
			return err
		}
	}
	if err := panelExec(tx, `INSERT INTO job_reviews(job_id,mode,version) VALUES(?,?,?) ON CONFLICT(job_id) DO UPDATE SET mode=excluded.mode,version=version+excluded.version`, id, mode, aid > 0); err != nil {
		return err
	}
	res, err := tx.Exec("UPDATE jobs SET status='pending',error='review_resume',event=?,not_before=0,updated=? WHERE id=? AND status=?", panelJSON(e), panelNow(), id, job["status"])
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return fmt.Errorf("revisão concorrente")
	}
	return nil
}
func autoResume(tx *sql.Tx, job Event, aid int64) (string, error) {
	why, err := resumeChecks(tx, job, true)
	if err != nil {
		return "", err
	}
	action, msg := "auto_resume", "Continuação enfileirada no mesmo pedido."
	if why != "" {
		action = "auto_resume_blocked"
		msg = "Retomada automática pendente. " + why
	} else if err = enqueueReview(tx, job, aid, "resume"); err != nil {
		return "", err
	}
	return msg, guardAudit(tx, panelNum(job["id"]), action, fmt.Sprintf("Autorização #%d. %s", aid, msg))
}
func panelResolution(tx *sql.Tx, id int64, p Event) (string, error) {
	g, err := guardInfo(tx, id)
	if err != nil {
		return "", err
	}
	if g["repeat_blocked"] != true {
		return "", panelError("Não há bloqueio repetido.")
	}
	input, _ := p["resolution_evidence"].(map[string]any)
	safe := Event{}
	normalize := func(e Event) string {
		return strings.ToLower(strings.Join(strings.Fields(e.str("change")), " ") + "\n" + strings.Join(strings.Fields(e.str("observed")), " "))
	}
	for _, k := range []string{"change", "observed"} {
		s := strings.TrimSpace(Event(input).str(k))
		if n := utf8.RuneCountInString(s); n < 12 || n > 1000 || panelUnsafe(s) {
			return "", panelError("Use 12 a 1000 caracteres sem credenciais em cada campo.")
		}
		safe[k] = s
	}
	previous, err := panelRows(tx, "SELECT evidence FROM review_guard_audit WHERE job_id=? AND action='resolution'", id)
	if err != nil {
		return "", err
	}
	for _, v := range previous {
		if normalize(panelDecode(v.str("evidence"))) == normalize(safe) {
			return "", panelError("Evidência já usada.")
		}
	}
	notes := panelJSON(safe)
	if err = panelExec(tx, "UPDATE review_guard SET repeat_blocked=0,evidence=? WHERE job_id=?", notes, id); err != nil {
		return "", err
	}
	return notes, guardAudit(tx, id, "resolution", notes)
}
func panelVersion(p Event, key string, want int64) bool {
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
func panelValidate(ctx context.Context, db *sql.DB, root string, id int64, p Event) (Event, error) {
	var raw, status, code string
	if err := db.QueryRow("SELECT event,status,coalesce(error,'') FROM jobs WHERE id=?", id).Scan(&raw, &status, &code); err != nil {
		return nil, err
	}
	if !validReview(status) || strings.HasPrefix(code, "tool_permission:") && p["tool_permission_confirmed"] != true {
		return nil, panelError("Confira o pedido e as permissões originais.")
	}
	e := panelDecode(raw)
	if e == nil {
		return nil, panelError("Evento inválido.")
	}
	e["_review_resume"] = true
	s := Slack{Root: root}
	msgs, err := s.History(ctx, e, "")
	if err != nil {
		return nil, panelError("Falha ao validar contexto no Slack.")
	}
	if len(msgs) > 8 {
		msgs = msgs[len(msgs)-8:]
	}
	preview := []Event{}
	for _, m := range msgs {
		if m.str("ts") != "" {
			preview = append(preview, Event{"ts": m.str("ts"), "text": panelClean(m.str("text"), 1000)})
		}
	}
	return Event{"context_preview": preview, "access": e.str("_context_access"), "event": raw}, nil
}

// Older watcher events omitted user. Only a fresh, exact Slack lookup may
// establish ownership. Never infer it from kind=request or a forwarded message.
func verifyPanelOwner(ctx context.Context, db *sql.DB, id int64, call func(context.Context, string, map[string]any) (Event, error)) error {
	var raw string
	if err := db.QueryRow("SELECT event FROM jobs WHERE id=?", id).Scan(&raw); err != nil {
		return err
	}
	e := panelDecode(raw)
	if panelOwner(e) {
		return nil
	}
	if e.str("kind") != "request" || e["user"] != nil || e.has("bot_id") || e.has("bot") || e.str("channel") == "" || e.str("ts") == "" {
		return panelError("Autoria não confirmada.")
	}
	ts := e.str("ts")
	reply, err := call(ctx, "conversations.replies", map[string]any{"channel": e.str("channel"), "ts": e.thread(), "latest": ts, "oldest": ts, "limit": 1, "inclusive": true})
	if err != nil || reply["ok"] != true {
		return panelError("Não foi possível verificar a autoria no Slack.")
	}
	for _, m := range slackItems(reply["messages"]) {
		if m.str("ts") != ts || m.str("user") != owner || m.has("bot_id") || m.has("bot") || !panelIn(m.str("subtype"), "", "file_share", "thread_broadcast") {
			continue
		}
		e["user"] = owner
		e["_authorization_identity_verified_at"] = panelNow()
		return transaction(db, func(tx *sql.Tx) error {
			result, err := tx.Exec("UPDATE jobs SET event=? WHERE id=? AND event=?", panelJSON(e), id, raw)
			if err != nil {
				return err
			}
			if n, _ := result.RowsAffected(); n != 1 {
				return panelError("Pedido alterado durante a verificação.")
			}
			return panelExec(tx, "INSERT INTO review_audit(job_id,at,action,notes) VALUES(?,?,'identity_verified','Autoria confirmada no Slack pela mensagem exata.')", id, panelNow())
		})
	}
	return panelError("A mensagem original não confirmou a autoria.")
}
func panelMutate(ctx context.Context, db *sql.DB, root string, id int64, p Event) (Event, error) {
	action := p.str("action")
	var err error
	var preview Event
	if action == "authorization_propose" {
		if err = verifyPanelOwner(ctx, db, id, Slack{Root: root}.Call); err != nil {
			return nil, err
		}
	}
	if action == "validate_context" {
		preview, err = panelValidate(ctx, db, root, id, p)
		if err != nil {
			return nil, err
		}
	}
	if action == "authorization_grant" {
		pass := p.str("approval_password")
		delete(p, "approval_password")
		if pass == "" || utf8.RuneCountInString(pass) > 200 {
			return nil, panelError("Confirme a senha do painel.")
		}
		result, err := remoteRPC(root, Event{"action": "verify", "candidate": pass})
		if err != nil || result["verified"] != true {
			return nil, panelError("Senha não confirmada. Verifique o acesso remoto ou use a DM do bot.")
		}
	}
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	job, err := panelOne(tx, "SELECT * FROM jobs WHERE id=?", id)
	if err != nil {
		return nil, err
	}
	if len(job) == 0 {
		return nil, panelError("Pedido não encontrado.")
	}
	msg := ""
	if strings.HasPrefix(action, "authorization_") {
		var v int64
		if err = tx.QueryRow("SELECT coalesce((SELECT version FROM authorization_versions WHERE job_id=?),0)", id).Scan(&v); err != nil {
			return nil, err
		}
		if !panelVersion(p, "authorization_version", v) {
			return nil, panelError("Proposta alterada. Atualize antes de decidir.")
		}
		if action == "authorization_propose" {
			_, err = proposeGrant(tx, id, p.str("proposal"), panelNum(p["ttl_minutes"]), 0, "")
		} else {
			msg, err = decideGrant(tx, id, panelNum(p["authorization_id"]), strings.TrimPrefix(action, "authorization_"), "panel", "")
		}
	} else {
		err = reviewMutation(tx, job, p, preview)
	}
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	out, err := panelDetails(db, root, id)
	if err != nil {
		return nil, err
	}
	if preview != nil {
		out["context_preview"] = preview["context_preview"]
	}
	if msg != "" {
		out["authorization_resume_message"] = msg
	}
	return out, nil
}
func reviewMutation(tx *sql.Tx, job, p, preview Event) error {
	id := panelNum(job["id"])
	action := p.str("action")
	if !validReview(job.str("status")) || !panelIn(action, "resume", "reconcile", "save", "complete", "validate_context", "record_resolution") {
		return panelError("Estado ou ação inválida.")
	}
	if preview != nil && preview["event"] != job["event"] {
		return panelError("Contexto alterado durante a validação.")
	}
	review, err := panelOne(tx, "SELECT * FROM job_reviews WHERE job_id=?", id)
	if err != nil {
		return err
	}
	if !panelVersion(p, "version", panelNum(review["version"])) {
		return panelError("Revisão alterada. Atualize o pedido.")
	}
	notes := p.str("notes")
	if utf8.RuneCountInString(notes) > 2000 || panelUnsafe(notes) {
		return panelError("Remova credenciais ou reduza a observação.")
	}
	permission := p["tool_permission_confirmed"] == true
	if panelIn(action, "validate_context", "resume", "reconcile") && strings.HasPrefix(job.str("error"), "tool_permission:") && !permission {
		return panelError("Autorize o aplicativo pelo fluxo original.")
	}
	if panelIn(action, "resume", "reconcile", "complete", "record_resolution") {
		var used int
		if err = tx.QueryRow("SELECT count(*) FROM job_leases WHERE job_id=? AND expires_at>?", id, panelNow()).Scan(&used); err != nil {
			return err
		}
		if used != 0 {
			return panelError("Pedido reservado.")
		}
	}
	if err = panelExec(tx, "INSERT OR IGNORE INTO job_reviews(job_id) VALUES(?)", id); err != nil {
		return err
	}
	if action == "record_resolution" {
		notes, err = panelResolution(tx, id, p)
		if err != nil {
			return err
		}
		if err = panelExec(tx, "UPDATE job_reviews SET version=version+1 WHERE job_id=?", id); err != nil {
			return err
		}
	} else {
		if err = panelExec(tx, "UPDATE job_reviews SET notes=?,reviewed_at=?,tool_permission_confirmed=?,version=version+1 WHERE job_id=?", notes, panelNow(), permission, id); err != nil {
			return err
		}
		if p["reviewed"] == true {
			if err = panelExec(tx, "INSERT OR REPLACE INTO history_acceptance VALUES(?,?)", id, panelNow()); err != nil {
				return err
			}
		}
		steps, ok := p["verified_steps"].([]any)
		if !ok && p["verified_steps"] != nil {
			return panelError("Etapas inválidas.")
		}
		for _, v := range steps {
			r, err := tx.Exec("UPDATE execution_steps SET verified_at=?,verified_note=? WHERE id=? AND job_id=?", panelNow(), notes, panelNum(v), id)
			if err != nil {
				return err
			}
			if n, _ := r.RowsAffected(); n != 1 {
				return panelError("Etapa não pertence ao pedido.")
			}
		}
	}
	switch action {
	case "complete":
		if err = panelExec(tx, "UPDATE job_reviews SET result=?,last_error=coalesce(last_error,?) WHERE job_id=?", "Concluído manualmente. "+notes, job["error"], id); err != nil {
			return err
		}
		err = panelExec(tx, "UPDATE jobs SET status='done',error=NULL,updated=? WHERE id=?", panelNow(), id)
	case "validate_context":
		if preview == nil {
			return panelError("Contexto não validado.")
		}
		g, x := guardInfo(tx, id)
		if x != nil {
			return x
		}
		if strings.HasPrefix(g.str("cause"), "context:") {
			if err = panelExec(tx, "UPDATE review_guard SET repeat_blocked=0 WHERE job_id=?", id); err != nil {
				return err
			}
			if err = guardAudit(tx, id, "context_validated", ""); err != nil {
				return err
			}
		}
		err = panelExec(tx, "UPDATE job_reviews SET context_access=?,context_checked_at=? WHERE job_id=?", preview.str("access"), panelNow(), id)
	case "resume":
		reason, x := resumeChecks(tx, job, false)
		if x != nil {
			return x
		}
		if reason != "" {
			return panelError(reason)
		}
		var pending int
		if err = tx.QueryRow("SELECT count(*) FROM execution_steps WHERE job_id=? AND may_mutate=1 AND status='completed' AND verified_at IS NULL", id).Scan(&pending); err != nil {
			return err
		}
		if pending != 0 || p["reviewed"] != true {
			return panelError("Confirme o histórico e os efeitos antes de retomar.")
		}
		err = enqueueReview(tx, job, 0, "resume")
	case "reconcile":
		var steering int
		if err = tx.QueryRow("SELECT count(*) FROM steering_messages WHERE source_job_id=?", id).Scan(&steering); err != nil {
			return err
		}
		if steering > 0 {
			return panelError("Confira o pedido principal.")
		}
		err = enqueueReview(tx, job, 0, "reconcile")
	}
	if err != nil {
		return err
	}
	return panelExec(tx, "INSERT INTO review_audit(job_id,at,action,notes) VALUES(?,?,?,?)", id, panelNow(), action, notes)
}
