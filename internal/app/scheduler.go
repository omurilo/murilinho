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

// Only the trusted dispatcher can classify a read-only request as independent.
// Never use a flag inside a Slack message as an authorization.
func initScheduler(db *sql.DB) error {
	_, err := db.Exec("CREATE TABLE IF NOT EXISTS go_background(job_id INTEGER PRIMARY KEY REFERENCES jobs(id), created REAL NOT NULL);CREATE TABLE IF NOT EXISTS job_owners(job_id INTEGER PRIMARY KEY, pid INTEGER NOT NULL)")
	return err
}
func delegateRead(tx *sql.Tx, id int64, now float64) error {
	var raw []byte
	if err := tx.QueryRow("SELECT event FROM jobs WHERE id=? AND kind='request' AND status='pending' AND parent_id IS NULL AND error IS NULL AND input_events IS NULL", id).Scan(&raw); err != nil {
		return err
	}
	e, ok := event.Parse(raw)
	action, _ := eventDecision(e)
	if !ok || action != "ai" || !isIndependent(e) {
		return fmt.Errorf("pedido não elegível")
	}
	_, err := tx.Exec("INSERT INTO go_background VALUES(?,?)", id, now)
	return err
}
func claimRead(tx *sql.Tx, now float64) (*Job, error) {
	var raw []byte
	j := Job{Background: true}
	err := tx.QueryRow(`SELECT j.id,j.conversation,j.motor,coalesce(j.model,''),j.event
 FROM go_background b JOIN jobs j ON j.id=b.job_id
 WHERE j.status='pending' AND j.error IS NULL AND j.not_before<=?1 AND j.parent_id IS NULL
 AND (SELECT count(*) FROM jobs WHERE status='running')<max(1,coalesce((SELECT CAST(value AS INTEGER) FROM config WHERE key='workers'),8))
 AND NOT EXISTS(SELECT 1 FROM job_leases l WHERE l.job_id=j.id AND l.expires_at>?1)
 AND NOT EXISTS(SELECT 1 FROM engine_pauses p WHERE p.motor=j.motor AND (p.until_at>?1 OR EXISTS(SELECT 1 FROM jobs a WHERE a.status='running' AND a.motor=j.motor)))
 AND NOT EXISTS(SELECT 1 FROM jobs a WHERE a.conversation=j.conversation AND a.id<j.id
   AND (a.status='retry_wait' OR (a.status='pending' AND NOT EXISTS(SELECT 1 FROM go_background b WHERE b.job_id=a.id AND a.error IS NULL))))
 ORDER BY j.id LIMIT 1`, now).Scan(&j.ID, &j.Conversation, &j.Motor, &j.Model, &raw)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	e, ok := event.Parse(raw)
	if !ok || !isIndependent(e) || event.Conversation(e) != j.Conversation {
		return nil, quarantine(tx, j.ID, causeEvent)
	}
	j.Events = []Event{e}
	// Deliberately leave Session empty. The active thread owns its provider session.
	result, err := tx.Exec("UPDATE jobs SET status='running',input_events=json_array(json(event)),updated=? WHERE id=? AND status='pending'", now, j.ID)
	if err != nil {
		return nil, err
	}
	if _, err = tx.Exec("DELETE FROM job_owners WHERE job_id=?", j.ID); err != nil {
		return nil, err
	}
	n, err := result.RowsAffected()
	if err != nil || n != 1 {
		return nil, fmt.Errorf("reserva concorrente")
	}
	return &j, nil
}

// A worker owns the job until it commits a result. Lost results require review.
type Worker func(context.Context, Job) (string, error)
type Dispatcher struct {
	DB            *sql.DB
	Foreground    Worker
	Investigation Worker
	Clock         func() time.Time
	// Settled closes once a drain can no longer claim anything.
	Settled chan struct{}
}

// recoverBackground is called only after the prior dispatcher is confirmed
// stopped. A ready response already persisted is left to the delivery path.
func recoverBackground(db *sql.DB, now time.Time) error {
	_, err := db.Exec(`UPDATE jobs SET status='needs_review',error='worker_unconfirmed',updated=?
 WHERE status='running' AND error IS NULL AND EXISTS(SELECT 1 FROM go_background b WHERE b.job_id=jobs.id)
 AND NOT EXISTS(SELECT 1 FROM job_owners o WHERE o.job_id=jobs.id)`, now.Unix())
	return err
}

func (d Dispatcher) readQueue(ctx context.Context, j Job) (string, error) {
	var running, waiting, review int
	err := d.DB.QueryRowContext(ctx, `SELECT
 count(CASE WHEN status='running' THEN 1 END),
 count(CASE WHEN status IN ('pending','retry_wait') THEN 1 END),
 count(CASE WHEN status='needs_review' THEN 1 END) FROM jobs WHERE id!=?`, j.ID).Scan(&running, &waiting, &review)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Consulta #%d · %d em execução, %d aguardando e %d em revisão.", j.ID, running, waiting, review), nil
}

func (d Dispatcher) reserve() (*Job, error) {
	tx, err := d.DB.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	now := float64(d.Clock().UnixNano()) / 1e9
	j, err := claim(tx, now)
	if err == nil && j == nil {
		j, err = claimRead(tx, now)
	}
	if err != nil {
		return nil, err
	}
	return j, tx.Commit()
}

// record keeps trying to save the end of a request. Without it the request
// would look running forever and hold its thread.
func (d Dispatcher) record(ctx context.Context, query string, args ...any) error {
	for fails := 1; ; fails++ {
		_, err := d.DB.Exec(query, args...)
		if err == nil || fails == 8 {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(routineWait(0, fails)):
		}
	}
}
func (d Dispatcher) work(ctx context.Context, j Job) (err error) {
	fn := d.Foreground
	if j.Background {
		fn = d.readQueue
		if !independentRead.MatchString(strings.TrimSpace(strings.ToLower(event.Mention.ReplaceAllString(j.Events[0].Str("text"), "")))) {
			fn = d.Investigation
		}
	}
	var answer string
	defer func() {
		if recover() != nil || err != nil || answer == "" {
			err = d.record(ctx, "UPDATE jobs SET status='needs_review',error='worker_unconfirmed',updated=? WHERE id=? AND status='running'", d.Clock().Unix(), j.ID)
			return
		}
		err = d.record(ctx, "UPDATE jobs SET status='ready',response=?,updated=? WHERE id=? AND status='running'", answer, d.Clock().Unix(), j.ID)
	}()
	answer, err = fn(ctx, j)
	return err
}

// The caller must hold exclusive consumer ownership before serving. Drain stops
// new claims. In-flight calls keep their context until completion.
func (d Dispatcher) Serve(ctx context.Context, drain <-chan struct{}) (err error) {
	if d.Foreground == nil || d.Clock == nil {
		return fmt.Errorf("configuração inválida")
	}
	if err := recoverBackground(d.DB, d.Clock()); err != nil {
		return err
	}

	// The two reservation queries enforce the live limit inside SQLite.
	// Allocate slots only for actual jobs, retaining their IDs until completion.
	type completion struct {
		slot int
		err  error
	}
	done := make(chan completion)
	var free []int
	active := 0
	// Neither a lost record nor a queue that cannot be read stops the others.
	release := func(c completion) {
		active--
		free = append(free, c.slot)
		if c.err != nil && ctx.Err() == nil {
			routineLog("atendimento", c.err.Error())
		}
	}
	defer func() {
		for active > 0 {
			release(<-done)
		}
	}()
	if d.Settled != nil {
		defer close(d.Settled) // runs before the wait above
	}
	fails := 0
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-drain:
			return nil
		case result := <-done:
			release(result)
			continue
		default:
		}
		var j *Job
		err := base.Guarded(func() (err error) { j, err = d.reserve(); return err })
		if err != nil {
			j = nil
			if fails++; fails&(fails-1) == 0 {
				routineLog("reserva", fmt.Sprintf("falha %d seguida: %v", fails, err))
			}
		} else {
			fails = 0
		}
		if j != nil {
			j.Slot = active
			if n := len(free); n != 0 {
				j.Slot = free[n-1]
				free = free[:n-1]
			}
			active++
			go func(job Job) { done <- completion{job.Slot, d.work(ctx, job)} }(*j)
			continue
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-drain:
			return nil
		case result := <-done:
			release(result)
		case <-time.After(routineWait(100*time.Millisecond, fails)):
		}
	}
}
