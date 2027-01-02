package app

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"murilinho/internal/base"
	"murilinho/internal/event"
)

// queueWait says why a request has not started. The reasons follow claim, in
// queue.go: when a condition changes there, it changes here too.
type queueWait struct {
	ID           int64
	Conversation string
	Event        Event
	Since        float64
	Busy         int64 // the request of the same thread that goes first
	Reason       string
}

const lineShown = 10

func queueWaits(q interface {
	Query(string, ...any) (*sql.Rows, error)
	QueryRow(string, ...any) *sql.Row
}, now float64) ([]queueWait, error) {
	var running, limit int
	if err := q.QueryRow("SELECT (SELECT count(*) FROM jobs WHERE status='running'),max(1,coalesce((SELECT CAST(value AS INTEGER) FROM config WHERE key='workers'),8))").Scan(&running, &limit); err != nil {
		return nil, err
	}
	rows, err := q.Query(`SELECT j.id,coalesce(j.conversation,''),j.event,j.created,j.not_before,coalesce(j.motor,''),
 coalesce((SELECT p.until_at FROM engine_pauses p WHERE p.motor=j.motor AND (p.until_at>?1 OR EXISTS(SELECT 1 FROM jobs a WHERE a.status='running' AND a.motor=j.motor))),0),
 CASE WHEN EXISTS(SELECT 1 FROM parallel_jobs q WHERE q.job_id=j.id AND q.state IN ('parallel','consult')) THEN 0
  ELSE coalesce((SELECT a.id FROM jobs a WHERE a.conversation=j.conversation AND a.id!=j.id AND NOT EXISTS(SELECT 1 FROM parallel_jobs q WHERE q.job_id=a.id AND q.state IN ('parallel','consult'))
   AND (a.status IN ('running','ready','error_ready','sending') OR (a.id<j.id AND a.status IN ('pending','retry_wait','local_quota','local_models')))
   ORDER BY a.status IN ('running','ready','error_ready','sending') DESC,a.id DESC LIMIT 1),0) END
 FROM jobs j WHERE j.status IN ('pending','retry_wait') AND j.kind!='incoming'
 AND NOT EXISTS(SELECT 1 FROM go_background b WHERE b.job_id=j.id AND j.status='pending' AND j.error IS NULL)
 ORDER BY CASE j.kind WHEN 'request' THEN 0 ELSE 1 END,j.id`, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []queueWait
	place := 0
	for rows.Next() {
		var w queueWait
		var raw, motor string
		var after, pause float64
		if err = rows.Scan(&w.ID, &w.Conversation, &raw, &w.Since, &after, &motor, &pause, &w.Busy); err != nil {
			return nil, err
		}
		w.Event = base.Parse(raw)
		clock := func(at float64) string { return time.Unix(int64(at), 0).Format("15:04") }
		switch {
		case w.Busy != 0:
			w.Reason = fmt.Sprintf("espera o #%d, da mesma conversa", w.Busy)
		case after > now:
			w.Reason = "nova tentativa às " + clock(after)
		case pause > now:
			w.Reason = "cota do " + motor + " pausada até " + clock(pause)
		case pause > 0:
			w.Reason = "conferindo a cota do " + motor
		case running >= limit:
			place++
			w.Reason = fmt.Sprintf("%dº da fila, vagas ocupadas: %d", place, limit)
		default:
			w.Reason = "começando"
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

func waitedFor(seconds float64) string {
	switch m := int(seconds / 60); {
	case m < 1:
		return "menos de 1min"
	case m < 60:
		return fmt.Sprintf("%dmin", m)
	default:
		return fmt.Sprintf("%dh%02dmin", m/60, m%60)
	}
}

// queueText lists who waits and why. Delegated people read it too, so it never
// says what a request is about.
func queueText(tx *sql.Tx, now float64) (string, error) {
	waits, err := queueWaits(tx, now)
	if err != nil || len(waits) == 0 {
		return "", err
	}
	var out strings.Builder
	out.WriteString("\n\nFila:")
	for i, w := range waits {
		if i == lineShown {
			fmt.Fprintf(&out, "\ne mais %d.", len(waits)-i)
			break
		}
		fmt.Fprintf(&out, "\n#%d · %s · há %s", w.ID, w.Reason, waitedFor(now-w.Since))
	}
	return out.String(), nil
}

// behind tells, next to what the running request is doing, which ones wait for
// it in the same thread.
func (r Runtime) behind(conversation string) string {
	if r.DB == nil {
		return ""
	}
	rows, err := r.DB.Query(`SELECT id FROM jobs j WHERE conversation=? AND status IN ('pending','retry_wait') AND kind!='incoming'
 AND NOT EXISTS(SELECT 1 FROM parallel_jobs q WHERE q.job_id=j.id AND q.state IN ('parallel','consult')) ORDER BY id LIMIT 4`, conversation)
	if err != nil {
		return ""
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id int64
		if rows.Scan(&id) != nil {
			return ""
		}
		ids = append(ids, fmt.Sprintf("#%d", id))
	}
	if len(ids) == 0 {
		return ""
	}
	if len(ids) == 4 {
		ids[3] = "…"
	}
	return " · na fila: " + strings.Join(ids, ", ")
}

// showWaits puts the reason as the status of a thread where nothing runs. A
// thread with a running request already shows it through its narrator.
func (r Runtime) showWaits(ctx context.Context, call func(context.Context, string, map[string]any) (Event, error), now float64) error {
	waits, err := queueWaits(r.DB, now)
	if err != nil {
		return err
	}
	shown := 0
	for _, w := range waits {
		if w.Busy != 0 || w.Reason == "começando" || now-w.Since < 10 || !event.FromOwner(w.Event) || !event.OwnerHome(w.Event.Str("channel")) {
			continue
		}
		if shown++; shown > lineShown {
			break
		}
		post, cancel := context.WithTimeout(ctx, 5*time.Second)
		_, _ = call(post, "assistant.threads.setStatus", Event{"channel_id": w.Event.Str("channel"), "thread_ts": event.Thread(w.Event), "status": "está na fila: " + w.Reason})
		cancel()
	}
	return nil
}
