package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func panelRandom() string {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("gerador de aleatoriedade indisponível")
	}
	return base64.RawURLEncoding.EncodeToString(b[:])
}
func panelEqual(a, b string) bool {
	return a != "" && b != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}
func panelPermalink(e Event) string {
	if strings.HasPrefix(e.str("permalink"), "https://") {
		return e.str("permalink")
	}
	return ""
}
func panelState(db *sql.DB, root string) (Event, error) {
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	s, err := status(tx)
	if err != nil {
		return nil, err
	}
	now := panelNow()
	hour := int64(now) / 3600 * 3600
	result := Event{"updates": updateStatus(tx, root), "now": now, "counts": s.Counts, "motor": s.Motor, "workers": s.Workers, "limits": Event{"min_workers": 1, "max_workers": maxWorkers}}
	jobs, err := panelRows(tx, `SELECT j.id,j.kind,j.motor,j.model,j.status,j.created,j.updated,j.parent_id,j.event,r.worker,r.stage,r.heartbeat,r.started,r.finished,r.prompt_chars,r.usage_json FROM jobs j LEFT JOIN job_runs r ON r.id=(SELECT max(x.id) FROM job_runs x WHERE x.job_id=j.id) WHERE j.kind!='incoming' AND j.status!='legacy_ignored' ORDER BY CASE j.status WHEN 'running' THEN 0 WHEN 'retry_wait' THEN 1 WHEN 'pending' THEN 1 WHEN 'needs_review' THEN 2 WHEN 'sending' THEN 2 WHEN 'ready' THEN 2 ELSE 3 END,j.id DESC LIMIT 120`)
	if err != nil {
		return nil, err
	}
	for _, j := range jobs {
		e := panelDecode(j.str("event"))
		delete(j, "event")
		j["title"] = panelText(e.str("text"), 180)
		j["permalink"] = panelPermalink(e)
		j["usage"] = panelDecode(j.str("usage_json"))
		delete(j, "usage_json")
	}
	result["jobs"] = jobs
	result["pauses"], err = panelRows(tx, "SELECT motor,until_at,known FROM engine_pauses")
	if err != nil {
		return nil, err
	}
	progress, err := panelRows(tx, "SELECT job_id,at,kind,label FROM progress WHERE kind!='heartbeat' ORDER BY id DESC LIMIT 100")
	if err != nil {
		return nil, err
	}
	for _, p := range progress {
		p["label"] = panelText(p.str("label"), 1500)
	}
	result["progress"] = progress
	// What waits for the owner right now, with the way to answer.
	approvals, err := panelRows(tx, `SELECT a.id,a.job_id,a.created,a.expires_at,a.proposal,j.event,
 coalesce((SELECT json_extract(n.event,'$.channel')||':'||json_extract(n.event,'$.delivery_ts') FROM jobs n WHERE n.event_key='notice:approval:'||a.id),'') notice
 FROM task_authorizations a JOIN jobs j ON j.id=a.job_id WHERE a.status='pending' AND a.expires_at>? ORDER BY a.created LIMIT 20`, now)
	if err != nil {
		return nil, err
	}
	for _, a := range approvals {
		proposal, e := panelDecode(a.str("proposal")), panelDecode(a.str("event"))
		what := providerObject(proposal["input"]).str("description")
		if what == "" {
			what = proposal.str("reason")
		}
		if what == "" {
			what = proposal.str("tool")
		}
		a["what"], a["title"] = panelText(what, 300), panelText(strings.Join(strings.Fields(e.str("text")), " "), 180)
		ch, ts, _ := strings.Cut(a.str("notice"), ":")
		a["permalink"] = slackLink(ch, ts)
		for _, k := range []string{"proposal", "event", "notice"} {
			delete(a, k)
		}
	}
	result["approvals"] = approvals
	var fs syscall.Statfs_t
	if err = syscall.Statfs(root, &fs); err != nil {
		return nil, err
	}
	var beat float64
	if err = tx.QueryRow("SELECT coalesce((SELECT cast(value AS REAL) FROM config WHERE key='heartbeat'),0)").Scan(&beat); err != nil {
		return nil, err
	}
	result["health"] = Event{"heartbeat": beat, "disk_free_bytes": uint64(fs.Bavail) * uint64(fs.Bsize), "disk_pause_bytes": 1 << 30}
	done, err := panelRows(tx, "SELECT updated FROM jobs WHERE status='done' AND updated>=? AND EXISTS(SELECT 1 FROM job_runs WHERE job_id=jobs.id)", now-86400)
	if err != nil {
		return nil, err
	}
	counts := map[int64]int{}
	recent := 0
	for _, r := range done {
		t := panelTime(r["updated"])
		if t >= now-3600 {
			recent++
		}
		counts[int64(t)/3600*3600]++
	}
	hourly := []Event{}
	for t := hour - 23*3600; t <= hour; t += 3600 {
		hourly = append(hourly, Event{"at": t, "count": counts[t]})
	}
	durations, err := panelRows(tx, "SELECT SUM(finished-started) AS seconds FROM job_runs WHERE job_id IN (SELECT id FROM jobs WHERE status='done' AND updated>=?) AND finished IS NOT NULL GROUP BY job_id HAVING SUM(finished-started)>=0 ORDER BY seconds", now-86400)
	if err != nil {
		return nil, err
	}
	var median any
	if n := len(durations); n > 0 {
		median = (panelTime(durations[(n-1)/2]["seconds"]) + panelTime(durations[n/2]["seconds"])) / 2
	}
	result["metrics"] = Event{"completed_24h": len(done), "completed_hour": recent, "hourly": hourly, "median_execution_seconds": median}
	return result, nil
}
func panelDetails(db *sql.DB, root string, id int64) (Event, error) {
	remote, _ := remoteRPC(root, Event{"action": "status"})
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
	e := panelDecode(job.str("event"))
	rev, err := panelOne(tx, "SELECT * FROM job_reviews WHERE job_id=?", id)
	if err != nil {
		return nil, err
	}
	cause := job.str("error")
	diag := cause
	if diag == "" {
		diag = rev.str("last_error")
	}
	if diag == "" {
		diag = "Sem erro registrado."
	}
	if label := map[string]string{"context:thread_not_found": "Thread indisponível. Confira a conversa original.", "context:channel_not_found": "Confira o acesso à conversa.", "tool_permission:computer_use": "Autorize o aplicativo no desktop pelo Computer Use.", "transport:thread_busy": "A sessão ainda está ocupada. Aguarde antes de retomar.", "transport:context_limit": "Limite de contexto atingido. Confira o checkpoint antes de compactar.", "quota_without_checkpoint": "Confira os efeitos anteriores antes de retomar.", "approval:manual_required": "A ferramenta requer aprovação pelo fluxo original.", causeDanger: "Comando bloqueado: parece ataque ou prompt injection. Confira a origem antes de retomar.", causeTime: timeNotice + " Retome aqui ou pelo botão no Slack.", causeLapsed: "A aprovação venceu sem resposta. Renove pelo botão no Slack ou retome aqui.", "AutoResumeAuthorizationError": "Autorização da retomada indisponível. Registre uma nova proposta."}[diag]; label != "" {
		diag = label
	}
	answer := rev.str("result")
	if answer == "" {
		answer = job.str("response")
	}
	out := Event{"id": id, "status": job["status"], "motor": job["motor"], "request": panelText(e.str("text"), 2000), "permalink": panelPermalink(e), "error_code": cause, "diagnostic": panelText(diag, 1500), "version": panelNum(rev["version"]), "notes": panelText(rev.str("notes"), 2000), "review_result": panelText(answer, 4000), "user_dm_access": panelOwner(e) && (e.has("_personal_dm") || strings.HasPrefix(e.str("channel"), "D")) && e.str("channel") != botDM, "tool_approval_required": strings.HasPrefix(cause, "tool_permission:"), "tool_permission_confirmed": panelFlag(rev["tool_permission_confirmed"]), "context_access": rev["context_access"], "context_checked_at": rev["context_checked_at"], "authorization_panel_ready": remote["approval_verification"] == true, "authorization_can_propose": canPropose(job.str("status")) && panelOwner(e)}
	if e.str("kind") == "request" && e["user"] == nil && canPropose(job.str("status")) {
		out["authorization_can_propose"] = true
	}
	queries := map[string]string{
		"runs":                "SELECT id,worker,started,finished,stage,session_id,tool_seen,prompt_chars,usage_json FROM job_runs WHERE job_id=? ORDER BY id",
		"steps":               "SELECT s.*,EXISTS(SELECT 1 FROM execution_payloads p WHERE p.run_id=s.run_id AND p.job_id=s.job_id AND p.provider_id=s.provider_id) AS detail_available FROM execution_steps s WHERE job_id=? ORDER BY id",
		"timeline":            "SELECT at,kind,label FROM progress WHERE job_id=? ORDER BY id DESC LIMIT 200",
		"authorizations":      "SELECT * FROM task_authorizations WHERE job_id=? ORDER BY id",
		"steering":            "SELECT source_job_id,kind,state,model,created,updated FROM steering_messages WHERE job_id=? ORDER BY created,source_job_id",
		"notification_status": "SELECT status,created,message_ts FROM review_notifications WHERE job_id=? ORDER BY created DESC LIMIT 3",
		"audit":               `SELECT at,action,notes FROM review_audit WHERE job_id=?1 UNION ALL SELECT at,'autorização: '||action,'#'||authorization_id||' · '||actor||' · '||source FROM authorization_audit WHERE job_id=?1 UNION ALL SELECT at,'guard:'||action,coalesce(evidence,'') FROM review_guard_audit WHERE job_id=?1 ORDER BY at DESC LIMIT 60`,
	}
	for k, q := range queries {
		rows, err := panelRows(tx, q, id)
		if err != nil {
			return nil, err
		}
		out[k] = rows
	}
	effects := false
	for _, r := range out["runs"].([]Event) {
		if panelFlag(r["tool_seen"]) {
			effects = true
		}
		if r.str("session_id") != "" {
			out["checkpoint"] = r["session_id"]
		}
	}
	for _, s := range out["steps"].([]Event) {
		s["detail_available"] = panelFlag(s["detail_available"])
		s["operation"] = panelText(s.str("operation"), 1000)
		s["verified_note"] = panelText(s.str("verified_note"), 2000)
	}
	for _, r := range out["timeline"].([]Event) {
		r["label"] = panelText(r.str("label"), 1500)
	}
	for _, r := range out["audit"].([]Event) {
		r["notes"] = panelText(r.str("notes"), 2000)
	}
	for _, a := range out["authorizations"].([]Event) {
		if panelIn(a.str("status"), "pending", "granted") && panelTime(a["expires_at"]) <= panelNow() {
			a["status"] = "expired"
		}
		a["slack_command"] = fmt.Sprintf("autorizar #%d #%d", id, panelNum(a["id"]))
	}
	flags, err := panelOne(tx, `SELECT coalesce((SELECT version FROM authorization_versions WHERE job_id=?1),0) version,EXISTS(SELECT 1 FROM history_acceptance WHERE job_id=?1) reviewed,(SELECT job_id FROM steering_messages WHERE source_job_id=?1) parent`, id)
	if err != nil {
		return nil, err
	}
	out["authorization_version"] = flags["version"]
	out["history_reviewed"] = panelFlag(flags["reviewed"])
	out["steering_parent_id"] = flags["parent"]
	lease, err := panelOne(tx, "SELECT owner,expires_at,notes FROM job_leases WHERE job_id=? AND expires_at>?", id, panelNow())
	if err != nil {
		return nil, err
	}
	if len(lease) > 0 {
		out["external_work"] = lease
	}
	out["review_guard"], err = guardInfo(tx, id)
	if err != nil {
		return nil, err
	}
	blocker, err := resumeChecks(tx, job, false)
	if err != nil {
		return nil, err
	}
	out["can_resume"] = blocker == ""
	out["can_reconcile"] = validReview(job.str("status")) && len(lease) == 0 && flags["parent"] == nil
	out["effects_possible"] = effects
	out["history_complete"] = !effects || len(out["steps"].([]Event)) > 0
	shared, err := panelOne(tx, "SELECT * FROM shared_handoffs WHERE conversation=?", job["conversation"])
	if err != nil {
		return nil, err
	}
	if len(shared) > 0 {
		shared["state"] = panelDecode(shared.str("state_json"))
		delete(shared, "state_json")
		out["shared_context"] = shared
	}
	return out, nil
}
func panelEvidence(db *sql.DB, id int64) (Event, error) {
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var exists int
	if err = tx.QueryRow("SELECT 1 FROM jobs WHERE id=?", id).Scan(&exists); err != nil {
		return nil, err
	}
	rows, err := panelRows(tx, `SELECT s.id,s.updated,p.input_text AS input,p.output_text AS output,p.cwd,p.kind,p.redacted,p.input_truncated,p.output_truncated,coalesce(p.note,'Comando e saída não foram gravados nesta execução.') AS note,p.run_id IS NOT NULL AS captured FROM execution_steps s LEFT JOIN execution_payloads p ON p.run_id=s.run_id AND p.provider_id=s.provider_id AND p.job_id=s.job_id WHERE s.job_id=? ORDER BY s.id`, id)
	if err != nil {
		return nil, err
	}
	for _, s := range rows {
		for _, k := range []string{"captured", "redacted", "input_truncated", "output_truncated"} {
			s[k] = panelFlag(s[k])
		}
	}
	return Event{"job_id": id, "steps": rows}, nil
}
func panelWorkers(db *sql.DB, p Event) (Event, error) {
	n := panelNum(p["workers"])
	if n < 1 || n > maxWorkers {
		return nil, panelError("Escolha um número inteiro positivo de workers.")
	}
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var prev int64
	if err = tx.QueryRow("SELECT coalesce((SELECT value FROM config WHERE key='workers'),8)").Scan(&prev); err != nil {
		return nil, err
	}
	if !panelVersion(p, "expected_workers", prev) {
		return nil, panelError("O limite mudou. Atualize o painel.")
	}
	if n != prev {
		if err = panelExec(tx, "INSERT OR REPLACE INTO config VALUES('workers',?)", n); err != nil {
			return nil, err
		}
		if err = panelExec(tx, "INSERT INTO panel_audit(at,action,before_value,after_value) VALUES(?,'parallelism',?,?)", panelNow(), prev, n); err != nil {
			return nil, err
		}
	}
	return Event{"workers": n, "previous_workers": prev, "changed": n != prev}, tx.Commit()
}

var panelPath = regexp.MustCompile("^/api/jobs/([1-9][0-9]*)(/review)?$")

func panelReply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func panelHandler(root string, db *sql.DB, port int) http.Handler {
	nonce := panelRandom()
	// Reads of several tables never hold the write lock of the queue.
	reads, err := openReadOnly(filepath.Join(root, "engine.sqlite3"))
	if err != nil {
		reads = db
	}
	metrics := &metricsCache{kept: map[int]Event{}}
	suffix := ":" + strconv.Itoa(port)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'")
		reject := func(code int, msg string) { panelReply(w, code, Event{"error": msg}) }
		origin := r.Header.Get("Origin")
		if !panelIn(r.Host, "localhost"+suffix, "127.0.0.1"+suffix) || origin != "" && origin != "http://"+r.Host || len(r.Header.Values("Origin")) > 1 {
			reject(403, "Origem inválida.")
			return
		}
		path := r.URL.RequestURI()
		m := panelPath.FindStringSubmatch(path)
		var id int64
		var err error
		var result Event
		if m != nil {
			id, err = strconv.ParseInt(m[1], 10, 64)
			if err != nil {
				reject(400, "Pedido inválido.")
				return
			}
		}
		switch r.Method {
		case "GET":
			switch {
			case path == "/":
				http.SetCookie(w, &http.Cookie{Name: "murilinho_review", Value: nonce, HttpOnly: true, SameSite: http.SameSiteStrictMode, Path: "/"})
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				_, _ = io.WriteString(w, strings.ReplaceAll(monitorHTML, "Murilinho · Central de operações", html.EscapeString(agentName)+" · Central de operações"))
				return
			case panelRead.MatchString(path) && r.URL.Path == "/api/activity":
				result, err = panelActivity(db, r.URL.Query())
			case panelRead.MatchString(path) && path == "/api/works":
				result, err = panelWorks(r.Context(), reads, root)
			case panelRead.MatchString(path) && strings.HasPrefix(path, "/api/works/"):
				id, _ = strconv.ParseInt(strings.TrimPrefix(path, "/api/works/"), 10, 64)
				result, err = panelWork(r.Context(), reads, root, id)
			case panelRead.MatchString(path) && r.URL.Path == "/api/metrics":
				days, _ := strconv.Atoi(r.URL.Query().Get("days"))
				result, err = metrics.get(r.Context(), reads, days, time.Now())
			case panelRead.MatchString(path) && path == "/api/admin":
				result, err = panelAdmin(r.Context(), reads, root)
			case panelRead.MatchString(path) && r.URL.Path == "/api/people":
				var found []Event
				found, err = slackPeople.search(r.Context(), root, r.URL.Query().Get("q"))
				result = Event{"people": found}
			case panelRead.MatchString(path):
				id, _ = strconv.ParseInt(strings.TrimPrefix(path, "/api/steps/"), 10, 64)
				result, err = panelStep(db, id)
			case path == "/api/escuta":
				result = Event{"phase": escutaPhase(time.Now()), "system": runtime.GOOS}
			case path == "/api/state":
				result, err = panelState(db, root)
			case m != nil && m[2] == "":
				result, err = panelDetails(db, root, id)
			case m != nil:
				result, err = panelEvidence(db, id)
			default:
				reject(404, "Não encontrado.")
				return
			}
		case "POST":
			cookie, x := r.Cookie("murilinho_review")
			if x != nil || !panelEqual(cookie.Value, nonce) || origin == "" || r.Header.Get("X-Murilinho-Review") != "1" {
				reject(403, "Recarregue o painel antes de alterar dados.")
				return
			}
			if strings.Split(r.Header.Get("Content-Type"), ";")[0] != "application/json" {
				reject(415, "JSON obrigatório.")
				return
			}
			if r.ContentLength <= 0 || r.ContentLength > 16000 || len(r.TransferEncoding) > 0 {
				reject(400, "Tamanho inválido.")
				return
			}
			data, x := io.ReadAll(http.MaxBytesReader(w, r.Body, 16000))
			p := panelDecode(string(data))
			if x != nil || p == nil {
				reject(400, "JSON inválido.")
				return
			}
			if path == "/api/settings/updates" {
				err = transaction(db, func(tx *sql.Tx) error {
					msg, e := updateCommand(tx, root, p.str("command"))
					result = Event{"message": msg}
					return e
				})
			} else if path == "/api/settings/parallelism" {
				result, err = panelWorkers(db, p)
			} else if path == "/api/admin" {
				result, err = panelChange(r.Context(), db, root, p)
			} else if m != nil && m[2] != "" {
				result, err = panelMutate(r.Context(), db, root, id, p)
			} else {
				reject(404, "Não encontrado.")
				return
			}
		default:
			reject(405, "Método inválido.")
			return
		}
		if err != nil {
			var e panelError
			if errors.Is(err, sql.ErrNoRows) || err == panelError("Pedido não encontrado.") {
				reject(404, "Pedido não encontrado.")
			} else if errors.As(err, &e) {
				reject(409, e.Error())
			} else {
				reject(503, "Confira o estado do pedido antes de repetir a ação.")
			}
			return
		}
		panelReply(w, 200, result)
	})
}
func servePanel(ctx context.Context, root string, db *sql.DB, l net.Listener) error {
	port := l.Addr().(*net.TCPAddr).Port
	srv := &http.Server{Handler: panelHandler(root, db, port), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 90 * time.Second, IdleTimeout: 60 * time.Second}
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = srv.Shutdown(stop)
		case <-done:
		}
	}()
	err := srv.Serve(l)
	if err == http.ErrServerClosed {
		return nil
	}
	return err
}
