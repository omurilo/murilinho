package app

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"syscall"
	"time"

	"murilinho/internal/event"
	"murilinho/internal/history"
)

// ingest persists the cursor and new jobs together. Only a complete line advances the cursor.
func ingest(tx *sql.Tx, f *os.File, now time.Time) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	inode := strconv.FormatUint(uint64(info.Sys().(*syscall.Stat_t).Ino), 10)
	var offset int64
	var saved, motor string
	err = tx.QueryRow(`SELECT (SELECT value FROM config WHERE key='offset'),
 coalesce((SELECT value FROM config WHERE key='log_inode'),?),
 (SELECT value FROM config WHERE key='motor')`, inode).Scan(&offset, &saved, &motor)
	if err != nil {
		return err
	}
	if saved != inode || info.Size() < offset {
		offset = 0
	}
	if _, err = f.Seek(offset, io.SeekStart); err != nil {
		return err
	}
	rd := bufio.NewReader(f)
	stamp := float64(now.UnixNano()) / 1e9
	for i := 0; i < 1000; i++ {
		line, err := rd.ReadBytes(10)
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		offset += int64(len(line))
		e, valid := event.Parse(line)
		if !valid {
			continue
		}
		if motor, err = accept(tx, e, string(line), motor, stamp); err != nil {
			return err
		}
	}
	_, err = tx.Exec("INSERT OR REPLACE INTO config(key,value) VALUES('offset',?),('log_inode',?),('motor',?)", offset, inode, motor)
	return err
}

// accept puts one message in the queue, or answers it at once. It returns the
// engine for the next ones, because the message may have changed it.
func accept(tx *sql.Tx, e Event, line, motor string, stamp float64) (string, error) {
	action, _ := eventDecision(e)
	state := "pending"
	var reply any
	if action == "ignore" {
		state = "ignored"
	}
	choice := motorChoice(e)
	if choice != "" {
		state = "ready"
		selected := choice
		if selected == "status" {
			selected = motor
		}
		reply = fmt.Sprintf("Motor ativo: *%s*. Vale para os próximos pedidos até você trocar.", selected)
	}
	result, err := tx.Exec(`INSERT INTO jobs(event_key,event,motor,created,updated,kind,conversation,status,response) VALUES(?,?,?,?,?,?,?,?,?) ON CONFLICT(event_key) DO NOTHING`, event.Key(e), line, motor, stamp, stamp, e.Str("kind"), event.Conversation(e), state, reply)
	if err != nil {
		return motor, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return motor, err
	}
	if count == 1 && choice != "" && choice != "status" {
		motor = choice
	}
	if count == 1 && state == "pending" {
		id, err := result.LastInsertId()
		if err != nil {
			return motor, err
		}
		// One message that cannot be handled must not hold the others.
		err = within(tx, func() error { return classify(tx, id, e, stamp) })
		if errors.Is(err, errItemLost) {
			return motor, err
		}
		if err != nil {
			if err = quarantine(tx, id, causeEvent); err != nil {
				return motor, err
			}
			if err = queueReview(tx, Job{ID: id, Events: []Event{e}}, causeEvent); err != nil {
				return motor, err
			}
		}
	}
	return motor, nil
}

type Job struct {
	Reason                                     string
	Slot                                       int
	Background                                 bool
	Parallel                                   bool // owner chose not to wait for the thread: own session
	Consult                                    bool // the controller found it only asks something: parallel, changes always ask
	ID                                         int64
	Motor, Conversation, Model, Session, Since string
	Events                                     []Event
}

func standaloneAgentEvent(e Event) bool {
	return e.Has("_reminder") || e.Has("_peer") || e.Has("_duo") || e.Has("_selected") || e.Has("_reference") || e.Has("_screen") && history.AboutScreen.MatchString(e.Str("text"))
}

// claim runs in a single immediate transaction on the isolated queue.
func claim(tx *sql.Tx, now float64) (*Job, error) {
	var j Job
	var status, reason, raw string
	var prev sql.NullString
	var created float64
	err := tx.QueryRow(`SELECT j.id,j.conversation,j.motor,coalesce(j.model,''),j.status,coalesce(j.error,''),j.event,j.input_events,j.created
 FROM jobs j WHERE j.status IN ('pending','retry_wait') AND j.not_before<=?1 AND j.created<=?1-1 AND j.kind!='incoming'
 AND NOT EXISTS(SELECT 1 FROM go_background b WHERE b.job_id=j.id AND j.status='pending' AND j.error IS NULL)
 AND (SELECT count(*) FROM jobs WHERE status='running')<max(1,coalesce((SELECT CAST(value AS INTEGER) FROM config WHERE key='workers'),8))
 AND (j.created<=?1-5 OR NOT EXISTS(SELECT 1 FROM jobs n WHERE n.conversation=j.conversation AND n.status='pending' AND n.created>?1-1.5))
 AND NOT EXISTS(SELECT 1 FROM job_leases l WHERE l.job_id=j.id AND l.expires_at>?1)
 AND NOT EXISTS(SELECT 1 FROM engine_pauses p WHERE p.motor=j.motor AND (p.until_at>?1 OR EXISTS(SELECT 1 FROM jobs a WHERE a.status='running' AND a.motor=j.motor)))
 AND (EXISTS(SELECT 1 FROM parallel_jobs q WHERE q.job_id=j.id AND q.state IN ('parallel','consult'))
  OR NOT EXISTS(SELECT 1 FROM jobs a WHERE a.conversation=j.conversation AND a.id!=j.id AND NOT EXISTS(SELECT 1 FROM parallel_jobs q WHERE q.job_id=a.id AND q.state IN ('parallel','consult'))
   AND (a.status IN ('running','ready','error_ready','sending') OR (a.id<j.id AND a.status IN ('pending','retry_wait','local_quota','local_models')))))
 ORDER BY CASE j.kind WHEN 'request' THEN 0 ELSE 1 END,j.id LIMIT 1`, now).Scan(&j.ID, &j.Conversation, &j.Motor, &j.Model, &status, &reason, &raw, &prev, &created)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	j.Reason = reason
	if reason != "" {
		if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM go_background WHERE job_id=?)", j.ID).Scan(&j.Background); err != nil {
			return nil, err
		}
	}
	if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM parallel_jobs WHERE job_id=?1 AND state IN ('parallel','consult')),EXISTS(SELECT 1 FROM parallel_jobs WHERE job_id=?1 AND state='consult')", j.ID).Scan(&j.Parallel, &j.Consult); err != nil {
		return nil, err
	}
	if prev.Valid {
		if err = json.Unmarshal([]byte(prev.String), &j.Events); err != nil {
			return nil, quarantine(tx, j.ID, causeEvent)
		}
	}
	if len(j.Events) == 0 {
		evt, ok := event.Parse([]byte(raw))
		if !ok {
			return nil, quarantine(tx, j.ID, causeEvent)
		}
		j.Events = []Event{evt}
	}
	if status == "pending" && reason != "review_resume" && !j.Consult && !standaloneAgentEvent(j.Events[0]) {
		rows, err := tx.Query(`SELECT id,event,coalesce(error,'') FROM jobs WHERE status='pending' AND conversation=? AND motor=? AND coalesce(model,'')=? AND created<=? AND id>? AND NOT EXISTS(SELECT 1 FROM job_leases l WHERE l.job_id=jobs.id AND l.expires_at>?) AND NOT EXISTS(SELECT 1 FROM go_background b WHERE b.job_id=jobs.id) ORDER BY id LIMIT 7`, j.Conversation, j.Motor, j.Model, created+5, j.ID, now)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var ids []int64
		for rows.Next() {
			var id int64
			var b []byte
			var cause string
			if err = rows.Scan(&id, &b, &cause); err != nil {
				return nil, err
			}
			e, ok := event.Parse(b)
			if !ok || standaloneAgentEvent(e) || e.Str("user") != j.Events[0].Str("user") || e.Str("kind") != j.Events[0].Str("kind") || cause == "review_resume" || e.Has("_auto_resume_authorization_id") {
				break
			}
			ids = append(ids, id)
			j.Events = append(j.Events, e)
		}
		if err = rows.Err(); err != nil {
			return nil, err
		}
		rows.Close()
		for _, id := range ids {
			if _, err = tx.Exec("UPDATE jobs SET status='batched',parent_id=? WHERE id=?", j.ID, id); err != nil {
				return nil, err
			}
		}
	}
	err = tx.QueryRow(`SELECT coalesce((SELECT session_id FROM job_runs WHERE job_id=?1 AND session_id IS NOT NULL ORDER BY id DESC LIMIT 1),(SELECT session_id FROM sessions WHERE conversation=?2 AND motor=?3),''),
 coalesce((SELECT last_ts FROM sessions WHERE conversation=?2 AND motor=?3),'')`, j.ID, j.Conversation, j.Motor).Scan(&j.Session, &j.Since)
	if err != nil {
		return nil, err
	}
	if j.Parallel {
		// The thread's session belongs to the request already running there.
		j.Since = ""
		if err = tx.QueryRow("SELECT coalesce((SELECT session_id FROM job_runs WHERE job_id=? AND session_id IS NOT NULL ORDER BY id DESC LIMIT 1),'')", j.ID).Scan(&j.Session); err != nil {
			return nil, err
		}
	}
	data, err := json.Marshal(j.Events)
	if j.Background {
		j.Session = ""
		j.Since = ""
	}
	if err != nil {
		return nil, err
	}
	if _, err = tx.Exec("DELETE FROM job_owners WHERE job_id=?", j.ID); err != nil {
		return nil, err
	}
	_, err = tx.Exec("UPDATE jobs SET status='running',updated=?,input_events=? WHERE id=?", now, string(data), j.ID)
	return &j, err
}
