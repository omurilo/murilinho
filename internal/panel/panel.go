// Package panel serves the page of the owner in the browser: requests, works,
// activity, metrics and administration. It applies the same rules as the
// commands of the chat, and asks the password for what gives power to someone or
// speaks for the owner.
package panel

import (
	"context"
	"database/sql"
	_ "embed"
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

	"murilinho/internal/activity"
	"murilinho/internal/approval"
	"murilinho/internal/base"
	"murilinho/internal/escuta"
	"murilinho/internal/event"
	"murilinho/internal/gate"
	"murilinho/internal/remote"
	"murilinho/internal/review"
	"murilinho/internal/room"
	"murilinho/internal/store"
	"murilinho/internal/upgrade"
)

// Event is a JSON object of the page.
type Event = base.Object

//go:embed web/monitor.html
var page string

// MaxWorkers is the largest number of requests at the same time.
const MaxWorkers = 1<<31 - 1

// Summary is the state of the queue.
type Summary struct {
	Motor   string
	Workers int
	Counts  map[string]int
}

// Program is what the panel asks to the rest of the bot.
type Program struct {
	Status func(tx *sql.Tx) (Summary, error)
	// Update runs a command about versions.
	Update func(tx *sql.Tx, root, command string) (string, error)
	// History reads the messages around a request.
	History func(ctx context.Context, e Event) ([]Event, error)
	// PullWatch returns the address of a PR of GitHub, or "".
	PullWatch func(link string) string
	// TalkWatch returns the conversation that a link of Slack points to, or "".
	TalkWatch func(link string, whole bool) (channel, thread string)
	// Follow starts to watch a conversation.
	Follow func(tx *sql.Tx, id int64, e Event, channel, thread string) (string, error)
	// Room is the conversation of the page, Queue receives what the owner wrote
	// there and Click runs a button.
	Room  *room.Room
	Queue func(tx *sql.Tx, e Event) error
	Click func(ctx context.Context, payload Event) error
}

func panelPermalink(e Event) string {
	if e.Str("channel") == event.Room {
		return slackLink(event.Room, event.Thread(e))
	}
	if strings.HasPrefix(e.Str("permalink"), "https://") {
		return e.Str("permalink")
	}
	return ""
}
func panelState(h Program, db *sql.DB, root string) (Event, error) {
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	s, err := h.Status(tx)
	if err != nil {
		return nil, err
	}
	now := store.Now()
	hour := int64(now) / 3600 * 3600
	result := Event{"slack": !event.PanelOnly(), "updates": upgrade.Status(tx, root), "now": now, "counts": s.Counts, "motor": s.Motor, "workers": s.Workers, "limits": Event{"min_workers": 1, "max_workers": MaxWorkers}}
	jobs, err := store.Rows(tx, `SELECT j.id,j.kind,j.motor,j.model,j.status,j.created,j.updated,j.parent_id,j.event,r.worker,r.stage,r.heartbeat,r.started,r.finished,r.prompt_chars,r.usage_json FROM jobs j LEFT JOIN job_runs r ON r.id=(SELECT max(x.id) FROM job_runs x WHERE x.job_id=j.id) WHERE j.kind!='incoming' AND j.status!='legacy_ignored' ORDER BY CASE j.status WHEN 'running' THEN 0 WHEN 'retry_wait' THEN 1 WHEN 'pending' THEN 1 WHEN 'needs_review' THEN 2 WHEN 'sending' THEN 2 WHEN 'ready' THEN 2 ELSE 3 END,j.id DESC LIMIT 120`)
	if err != nil {
		return nil, err
	}
	for _, j := range jobs {
		e := base.Parse(j.Str("event"))
		delete(j, "event")
		j["title"] = activity.Text(e.Str("text"), 180)
		j["permalink"] = panelPermalink(e)
		j["usage"] = base.Parse(j.Str("usage_json"))
		delete(j, "usage_json")
	}
	result["jobs"] = jobs
	result["pauses"], err = store.Rows(tx, "SELECT motor,until_at,known FROM engine_pauses")
	if err != nil {
		return nil, err
	}
	progress, err := store.Rows(tx, "SELECT job_id,at,kind,label FROM progress WHERE kind!='heartbeat' ORDER BY id DESC LIMIT 100")
	if err != nil {
		return nil, err
	}
	for _, p := range progress {
		p["label"] = activity.Text(p.Str("label"), 1500)
	}
	result["progress"] = progress
	// What waits for the owner right now, with the way to answer.
	approvals, err := store.Rows(tx, `SELECT a.id,a.job_id,a.created,a.expires_at,a.proposal,j.event,
 coalesce((SELECT json_extract(n.event,'$.channel')||':'||json_extract(n.event,'$.delivery_ts') FROM jobs n WHERE n.event_key='notice:approval:'||a.id),'') notice
 FROM task_authorizations a JOIN jobs j ON j.id=a.job_id WHERE a.status='pending' AND a.expires_at>? ORDER BY a.created LIMIT 20`, now)
	if err != nil {
		return nil, err
	}
	for _, a := range approvals {
		proposal, e := base.Parse(a.Str("proposal")), base.Parse(a.Str("event"))
		what := base.Map(proposal["input"]).Str("description")
		if what == "" {
			what = proposal.Str("reason")
		}
		if what == "" {
			what = proposal.Str("tool")
		}
		a["what"], a["title"] = activity.Text(what, 300), activity.Text(strings.Join(strings.Fields(e.Str("text")), " "), 180)
		ch, ts, _ := strings.Cut(a.Str("notice"), ":")
		if ch == event.Room {
			ts = event.Thread(e)
		}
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
	done, err := store.Rows(tx, "SELECT updated FROM jobs WHERE status='done' AND updated>=? AND EXISTS(SELECT 1 FROM job_runs WHERE job_id=jobs.id)", now-86400)
	if err != nil {
		return nil, err
	}
	counts := map[int64]int{}
	recent := 0
	for _, r := range done {
		t := store.Float(r["updated"])
		if t >= now-3600 {
			recent++
		}
		counts[int64(t)/3600*3600]++
	}
	hourly := []Event{}
	for t := hour - 23*3600; t <= hour; t += 3600 {
		hourly = append(hourly, Event{"at": t, "count": counts[t]})
	}
	durations, err := store.Rows(tx, "SELECT SUM(finished-started) AS seconds FROM job_runs WHERE job_id IN (SELECT id FROM jobs WHERE status='done' AND updated>=?) AND finished IS NOT NULL GROUP BY job_id HAVING SUM(finished-started)>=0 ORDER BY seconds", now-86400)
	if err != nil {
		return nil, err
	}
	var median any
	if n := len(durations); n > 0 {
		median = (store.Float(durations[(n-1)/2]["seconds"]) + store.Float(durations[n/2]["seconds"])) / 2
	}
	result["metrics"] = Event{"completed_24h": len(done), "completed_hour": recent, "hourly": hourly, "median_execution_seconds": median}
	return result, nil
}

// Details is everything the page shows about one request.
func Details(h Program, db *sql.DB, root string, id int64) (Event, error) {
	remote, _ := remote.Ask(root, Event{"action": "status"})
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	job, err := store.One(tx, "SELECT * FROM jobs WHERE id=?", id)
	if err != nil {
		return nil, err
	}
	if len(job) == 0 {
		return nil, approval.Refused("Pedido não encontrado.")
	}
	e := base.Parse(job.Str("event"))
	rev, err := store.One(tx, "SELECT * FROM job_reviews WHERE job_id=?", id)
	if err != nil {
		return nil, err
	}
	cause := job.Str("error")
	diag := cause
	if diag == "" {
		diag = rev.Str("last_error")
	}
	if diag == "" {
		diag = "Sem erro registrado."
	}
	if label := map[string]string{"context:thread_not_found": "Thread indisponível. Confira a conversa original.", "context:channel_not_found": "Confira o acesso à conversa.", "tool_permission:computer_use": "Autorize o aplicativo no desktop pelo Computer Use.", "transport:thread_busy": "A sessão ainda está ocupada. Aguarde antes de retomar.", "transport:context_limit": "Limite de contexto atingido. Confira o checkpoint antes de compactar.", "quota_without_checkpoint": "Confira os efeitos anteriores antes de retomar.", "approval:manual_required": "A ferramenta requer aprovação pelo fluxo original.", gate.CauseDanger: "Comando bloqueado: parece ataque ou prompt injection. Confira a origem antes de retomar.", review.CauseTime: review.TimeNotice + " Retome aqui ou pelo botão no Slack.", review.CauseLapsed: "A aprovação venceu sem resposta. Renove pelo botão no Slack ou retome aqui.", "AutoResumeAuthorizationError": "Autorização da retomada indisponível. Registre uma nova proposta."}[diag]; label != "" {
		diag = label
	}
	answer := rev.Str("result")
	if answer == "" {
		answer = job.Str("response")
	}
	out := Event{"id": id, "status": job["status"], "motor": job["motor"], "request": activity.Text(e.Str("text"), 2000), "permalink": panelPermalink(e), "error_code": cause, "diagnostic": activity.Text(diag, 1500), "version": store.Int(rev["version"]), "notes": activity.Text(rev.Str("notes"), 2000), "review_result": activity.Text(answer, 4000), "user_dm_access": event.FromOwner(e) && (e.Has("_personal_dm") || strings.HasPrefix(e.Str("channel"), "D")) && e.Str("channel") != event.BotDM, "tool_approval_required": strings.HasPrefix(cause, "tool_permission:"), "tool_permission_confirmed": store.Flag(rev["tool_permission_confirmed"]), "context_access": rev["context_access"], "context_checked_at": rev["context_checked_at"], "authorization_panel_ready": remote["approval_verification"] == true || h.Room != nil && h.Room.Ready(), "authorization_can_propose": approval.CanPropose(job.Str("status")) && event.FromOwner(e)}
	if e.Str("kind") == "request" && e["user"] == nil && approval.CanPropose(job.Str("status")) {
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
		rows, err := store.Rows(tx, q, id)
		if err != nil {
			return nil, err
		}
		out[k] = rows
	}
	effects := false
	for _, r := range out["runs"].([]Event) {
		if store.Flag(r["tool_seen"]) {
			effects = true
		}
		if r.Str("session_id") != "" {
			out["checkpoint"] = r["session_id"]
		}
	}
	for _, s := range out["steps"].([]Event) {
		s["detail_available"] = store.Flag(s["detail_available"])
		s["operation"] = activity.Text(s.Str("operation"), 1000)
		s["verified_note"] = activity.Text(s.Str("verified_note"), 2000)
	}
	for _, r := range out["timeline"].([]Event) {
		r["label"] = activity.Text(r.Str("label"), 1500)
	}
	for _, r := range out["audit"].([]Event) {
		r["notes"] = activity.Text(r.Str("notes"), 2000)
	}
	for _, a := range out["authorizations"].([]Event) {
		if base.In(a.Str("status"), "pending", "granted") && store.Float(a["expires_at"]) <= store.Now() {
			a["status"] = "expired"
		}
		a["slack_command"] = fmt.Sprintf("autorizar #%d #%d", id, store.Int(a["id"]))
	}
	flags, err := store.One(tx, `SELECT coalesce((SELECT version FROM authorization_versions WHERE job_id=?1),0) version,EXISTS(SELECT 1 FROM history_acceptance WHERE job_id=?1) reviewed,(SELECT job_id FROM steering_messages WHERE source_job_id=?1) parent`, id)
	if err != nil {
		return nil, err
	}
	out["authorization_version"] = flags["version"]
	out["history_reviewed"] = store.Flag(flags["reviewed"])
	out["steering_parent_id"] = flags["parent"]
	lease, err := store.One(tx, "SELECT owner,expires_at,notes FROM job_leases WHERE job_id=? AND expires_at>?", id, store.Now())
	if err != nil {
		return nil, err
	}
	if len(lease) > 0 {
		out["external_work"] = lease
	}
	out["review_guard"], err = review.Guard(tx, id)
	if err != nil {
		return nil, err
	}
	blocker, err := review.Check(tx, job, false)
	if err != nil {
		return nil, err
	}
	out["can_resume"] = blocker == ""
	out["can_reconcile"] = review.Open(job.Str("status")) && len(lease) == 0 && flags["parent"] == nil
	out["effects_possible"] = effects
	out["history_complete"] = !effects || len(out["steps"].([]Event)) > 0
	shared, err := store.One(tx, "SELECT * FROM shared_handoffs WHERE conversation=?", job["conversation"])
	if err != nil {
		return nil, err
	}
	if len(shared) > 0 {
		shared["state"] = base.Parse(shared.Str("state_json"))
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
	rows, err := store.Rows(tx, `SELECT s.id,s.updated,p.input_text AS input,p.output_text AS output,p.cwd,p.kind,p.redacted,p.input_truncated,p.output_truncated,coalesce(p.note,'Comando e saída não foram gravados nesta execução.') AS note,p.run_id IS NOT NULL AS captured FROM execution_steps s LEFT JOIN execution_payloads p ON p.run_id=s.run_id AND p.provider_id=s.provider_id AND p.job_id=s.job_id WHERE s.job_id=? ORDER BY s.id`, id)
	if err != nil {
		return nil, err
	}
	for _, s := range rows {
		for _, k := range []string{"captured", "redacted", "input_truncated", "output_truncated"} {
			s[k] = store.Flag(s[k])
		}
	}
	return Event{"job_id": id, "steps": rows}, nil
}

// SetWorkers changes how many requests run at the same time.
func SetWorkers(db *sql.DB, p Event) (Event, error) {
	n := store.Int(p["workers"])
	if n < 1 || n > MaxWorkers {
		return nil, approval.Refused("Escolha um número inteiro positivo de workers.")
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
	if !review.SameVersion(p, "expected_workers", prev) {
		return nil, approval.Refused("O limite mudou. Atualize o painel.")
	}
	if n != prev {
		if err = store.Exec(tx, "INSERT OR REPLACE INTO config VALUES('workers',?)", n); err != nil {
			return nil, err
		}
		if err = store.Exec(tx, "INSERT INTO panel_audit(at,action,before_value,after_value) VALUES(?,'parallelism',?,?)", store.Now(), prev, n); err != nil {
			return nil, err
		}
	}
	return Event{"workers": n, "previous_workers": prev, "changed": n != prev}, tx.Commit()
}

// Jobs are the routes of one request.
var Jobs = regexp.MustCompile("^/api/jobs/([1-9][0-9]*)(/review)?$")

// Handler answers the page and its API, only to this machine.
func Handler(h Program, root string, db *sql.DB, port int) http.Handler {
	nonce := base.Random()
	// Reads of several tables never hold the write lock of the queue.
	reads, err := store.OpenReadOnly(filepath.Join(root, "engine.sqlite3"))
	if err != nil {
		reads = db
	}
	metrics := &metricsCache{kept: map[int]Event{}}
	suffix := ":" + strconv.Itoa(port)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'")
		reject := func(code int, msg string) { base.Reply(w, code, Event{"error": msg}) }
		origin := r.Header.Get("Origin")
		if !base.In(r.Host, "localhost"+suffix, "127.0.0.1"+suffix) || origin != "" && origin != "http://"+r.Host || len(r.Header.Values("Origin")) > 1 {
			reject(403, "Origem inválida.")
			return
		}
		path := r.URL.RequestURI()
		m := Jobs.FindStringSubmatch(path)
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
		if Talks.MatchString(path) {
			h.talk(w, r, nonce)
			return
		}
		switch r.Method {
		case "GET":
			switch {
			case path == "/":
				http.SetCookie(w, &http.Cookie{Name: "murilinho_review", Value: nonce, HttpOnly: true, SameSite: http.SameSiteStrictMode, Path: "/"})
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				_, _ = io.WriteString(w, strings.ReplaceAll(page, "Murilinho · Central de operações", html.EscapeString(event.BotName)+" · Central de operações"))
				return
			case Reads.MatchString(path) && r.URL.Path == "/api/activity":
				result, err = activity.Page(db, r.URL.Query(), approval.MessageNotice)
			case Reads.MatchString(path) && path == "/api/works":
				result, err = panelWorks(r.Context(), reads, root)
			case Reads.MatchString(path) && strings.HasPrefix(path, "/api/works/"):
				id, _ = strconv.ParseInt(strings.TrimPrefix(path, "/api/works/"), 10, 64)
				result, err = panelWork(r.Context(), reads, root, id)
			case Reads.MatchString(path) && r.URL.Path == "/api/metrics":
				days, _ := strconv.Atoi(r.URL.Query().Get("days"))
				result, err = metrics.get(r.Context(), reads, days, time.Now())
			case Reads.MatchString(path) && path == "/api/admin":
				result, err = panelAdmin(r.Context(), h, reads, root)
			case Reads.MatchString(path) && r.URL.Path == "/api/people":
				var found []Event
				found, err = People.search(r.Context(), root, r.URL.Query().Get("q"))
				result = Event{"people": found}
			case Reads.MatchString(path):
				id, _ = strconv.ParseInt(strings.TrimPrefix(path, "/api/steps/"), 10, 64)
				result, err = activity.Step(db, id)
			case path == "/api/escuta":
				result = Event{"phase": escuta.Phase(time.Now()), "system": runtime.GOOS}
			case path == "/api/state":
				result, err = panelState(h, db, root)
			case m != nil && m[2] == "":
				result, err = Details(h, db, root, id)
			case m != nil:
				result, err = panelEvidence(db, id)
			default:
				reject(404, "Não encontrado.")
				return
			}
		case "POST":
			p, code, why := body(w, r, nonce, 16000)
			if p == nil {
				reject(code, why)
				return
			}
			if path == "/api/settings/updates" {
				err = store.Tx(db, func(tx *sql.Tx) error {
					msg, e := h.Update(tx, root, p.Str("command"))
					result = Event{"message": msg}
					return e
				})
			} else if path == "/api/settings/parallelism" {
				result, err = SetWorkers(db, p)
			} else if path == "/api/admin" {
				result, err = panelChange(r.Context(), h, db, root, p)
			} else if m != nil && m[2] != "" {
				result, err = Mutate(r.Context(), h, db, root, id, p)
			} else {
				reject(404, "Não encontrado.")
				return
			}
		default:
			reject(405, "Método inválido.")
			return
		}
		if err != nil {
			var e approval.Refused
			if errors.Is(err, sql.ErrNoRows) || err == approval.Refused("Pedido não encontrado.") {
				reject(404, "Pedido não encontrado.")
			} else if errors.As(err, &e) {
				reject(409, e.Error())
			} else {
				reject(503, "Confira o estado do pedido antes de repetir a ação.")
			}
			return
		}
		base.Reply(w, 200, result)
	})
}

// ownPage reports a change asked by the page that this run served.
func ownPage(r *http.Request, nonce string) bool {
	cookie, err := r.Cookie("murilinho_review")
	return err == nil && base.Equal(cookie.Value, nonce) && r.Header.Get("Origin") != "" && r.Header.Get("X-Murilinho-Review") == "1"
}

// body reads what the page sent. Another site, or a page opened before this
// run, is refused.
func body(w http.ResponseWriter, r *http.Request, nonce string, limit int64) (Event, int, string) {
	if !ownPage(r, nonce) {
		return nil, 403, "Recarregue o painel antes de alterar dados."
	}
	if strings.Split(r.Header.Get("Content-Type"), ";")[0] != "application/json" {
		return nil, 415, "JSON obrigatório."
	}
	if r.ContentLength <= 0 || r.ContentLength > limit || len(r.TransferEncoding) > 0 {
		return nil, 400, "Tamanho inválido."
	}
	data, x := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	p := base.Parse(string(data))
	if x != nil || p == nil {
		return nil, 400, "JSON inválido."
	}
	return p, 0, ""
}

// Serve runs the page until the context ends.
func Serve(ctx context.Context, h Program, root string, db *sql.DB, l net.Listener) error {
	port := l.Addr().(*net.TCPAddr).Port
	srv := &http.Server{Handler: Handler(h, root, db, port), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 90 * time.Second, IdleTimeout: 60 * time.Second}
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

// Reads lists the read-only routes of the activity page, for the local
// panel and for the tunnel in front of it.
var Reads = regexp.MustCompile(`^/api/(?:activity(?:\?[\w=&%.~+*()!'-]{0,600})?|steps/[1-9][0-9]{0,17}|works(?:/[1-9][0-9]{0,17})?|metrics\?days=(?:7|14|30|90)|admin|people\?q=[\w=&%.~+*()!'-]{0,300})$`)
