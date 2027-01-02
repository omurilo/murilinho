// Package works keeps what a person asked for as a whole: the specialist that
// leads it, its phases, the plan and what proves that each phase is over. The
// engine moves a work through the tools of Desk, and the package checks what
// can be checked.
//
// A work never grants a permission, and the package knows neither Slack nor
// the queue: internal/app says whose work it is and reads the PRs.
package works

import (
	"database/sql"
	"fmt"

	"murilinho/internal/base"
	"murilinho/internal/store"
)

const (
	Running    = "running"
	WaitsOwner = "owner" // waits for who asked
	WaitsOther = "other" // waits for someone else or for an hour
	Done       = "done"
	Stopped    = "stopped"

	planGuide    = "guide" // recorded and followed, nobody was asked
	planAsked    = "asked"
	planApproved = "approved"
	planChanged  = "changed" // approved with changes
)

const workDepth = 6 // open works, one inside the other

// Event is a JSON object, as the engine sends and receives it.
type Event = base.Object

// Phase is one step of a work, in order.
type Phase struct {
	Pos                      int
	Name, Title, Exit, Proof string
	State, Evidence          string // pending, active, done, skipped
	Checked                  bool
	Job                      int64
	Started, Finished        float64
	Rounds                   int
}

// Work is one request as a whole, with the phases of its specialist.
type Work struct {
	ID, Parent, Job, Touched int64
	Name, Title, Status      string
	Requester, Conversation  string
	PlanState, Note          string
	Plan                     Event
	Phases                   []Phase
	spec                     Specialist
	Created, Updated         float64
}

// Active is the current phase, or nil.
func (w *Work) Active() *Phase {
	for i := range w.Phases {
		if w.Phases[i].State == "active" {
			return &w.Phases[i]
		}
	}
	return nil
}

func (w *Work) plans() bool {
	for _, p := range w.Phases {
		if p.Proof == proofPlan {
			return true
		}
	}
	return false
}

func (w *Work) summary() Event {
	var phases []Event
	for _, p := range w.Phases {
		e := Event{"fase": p.Name, "estado": map[string]string{"pending": "pendente", "active": "atual", "done": "concluída", "skipped": "pulada"}[p.State]}
		if p.Evidence != "" {
			e["registro"] = p.Evidence
		}
		phases = append(phases, e)
	}
	out := Event{"numero": w.ID, "especialista": w.Name, "titulo": w.Title, "situacao": map[string]string{Running: "andando", WaitsOwner: "esperando quem pediu", WaitsOther: "esperando outra pessoa"}[w.Status], "fases": phases}
	if w.Note != "" {
		out["espera"] = w.Note
	}
	if len(w.Plan) > 0 {
		out["plano"] = w.Plan
	}
	return out
}

type rowsQuery interface {
	store.Query
	Query(string, ...any) (*sql.Rows, error)
}

const workColumns = "SELECT id,parent,job_id,touched,specialist,title,status,requester,conversation,plan_state,note,plan,created,updated FROM works "

// readWork loads one work with its phases. sql.ErrNoRows means there is none.
func readWork(q rowsQuery, where string, args ...any) (*Work, error) {
	w := &Work{}
	var plan string
	err := q.QueryRow(workColumns+where, args...).Scan(&w.ID, &w.Parent, &w.Job, &w.Touched, &w.Name, &w.Title, &w.Status, &w.Requester, &w.Conversation, &w.PlanState, &w.Note, &plan, &w.Created, &w.Updated)
	if err != nil {
		return nil, err
	}
	w.Plan = base.Parse(plan)
	rows, err := q.Query("SELECT pos,name,title,exit,proof,state,evidence,checked,job_id,started,finished,rounds FROM work_phases WHERE work_id=? ORDER BY pos", w.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var p Phase
		if err = rows.Scan(&p.Pos, &p.Name, &p.Title, &p.Exit, &p.Proof, &p.State, &p.Evidence, &p.Checked, &p.Job, &p.Started, &p.Finished, &p.Rounds); err != nil {
			return nil, err
		}
		w.Phases = append(w.Phases, p)
	}
	return w, rows.Err()
}

// ByID reads one work.
func ByID(q rowsQuery, id int64) (*Work, error) { return readWork(q, "WHERE id=?", id) }

// Moved is the open work that a request moved, or nil.
func Moved(q rowsQuery, job int64) *Work {
	w, err := readWork(q, "WHERE touched=? AND status NOT IN ('done','stopped') ORDER BY id DESC LIMIT 1", job)
	if err != nil {
		return nil
	}
	return w
}

// Led is the work that a request of a person moved, even if it has ended. An
// open one comes first.
func Led(q rowsQuery, conversation, requester string, job int64) *Work {
	w, err := readWork(q, "WHERE conversation=? AND requester=? AND touched=? ORDER BY CASE WHEN status IN ('done','stopped') THEN 1 ELSE 0 END,id DESC LIMIT 1", conversation, requester, job)
	if err != nil {
		return nil
	}
	return w
}

// Open lists the works still going, the latest first.
func Open(tx *sql.Tx) ([]*Work, error) {
	return list(tx, "WHERE status NOT IN ('done','stopped') ORDER BY updated DESC LIMIT 100")
}

// Ended lists the last works that finished or were stopped.
func Ended(tx *sql.Tx) ([]*Work, error) {
	return list(tx, "WHERE status IN ('done','stopped') ORDER BY updated DESC LIMIT 40")
}

func list(tx *sql.Tx, where string) (out []*Work, err error) {
	rows, err := store.Rows(tx, "SELECT id FROM works "+where)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		w, err := ByID(tx, store.Int(r["id"]))
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, nil
}

// currentWork is the innermost open work of a person in a thread. Two people
// in one thread never move each other's work.
func currentWork(q rowsQuery, conversation, requester string) (*Work, error) {
	w, err := readWork(q, "WHERE conversation=? AND requester=? AND status NOT IN ('done','stopped') ORDER BY id DESC LIMIT 1", conversation, requester)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return w, err
}

func workEvent(tx *sql.Tx, id, job int64, kind, text string) error {
	_, err := tx.Exec("INSERT INTO work_events(work_id,job_id,at,kind,text) VALUES(?,?,?,?,?)", id, job, store.Now(), kind, workCut(text, 1000))
	return err
}

func startPhases(tx *sql.Tx, id, job int64, s Specialist) error {
	if _, err := tx.Exec("DELETE FROM work_phases WHERE work_id=?", id); err != nil {
		return err
	}
	now := store.Now()
	for i, p := range s.Phases {
		state, started := "pending", 0.0
		if i == 0 {
			state, started = "active", now
		}
		if _, err := tx.Exec("INSERT INTO work_phases(work_id,pos,name,title,exit,proof,state,evidence,checked,job_id,started,finished,rounds) VALUES(?,?,?,?,?,?,?,'',0,?,?,0,0)", id, i+1, p.Name, p.Title, p.Exit, p.Proof, state, job, started); err != nil {
			return err
		}
	}
	return nil
}

// Create starts a work at the first phase of its specialist.
func Create(tx *sql.Tx, conversation, requester string, job, parent int64, title string, s Specialist) (int64, error) {
	now := store.Now()
	res, err := tx.Exec("INSERT INTO works(conversation,requester,specialist,title,parent,status,plan,plan_state,note,job_id,touched,created,updated) VALUES(?,?,?,?,?,?,'{}','','',?,?,?,?)", conversation, requester, s.Name, title, parent, Running, job, job, now, now)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err == nil {
		err = startPhases(tx, id, job, s)
	}
	if err == nil {
		err = workEvent(tx, id, job, "open", s.Name+": "+title)
	}
	return id, err
}

// switchWork changes the way of working and starts its phases over. What was
// done stays in the history.
func switchWork(tx *sql.Tx, w *Work, job int64, s Specialist) error {
	if _, err := tx.Exec("UPDATE works SET specialist=?,status=?,plan='{}',plan_state='',note='',touched=?,updated=? WHERE id=?", s.Name, Running, job, store.Now(), w.ID); err != nil {
		return err
	}
	if err := startPhases(tx, w.ID, job, s); err != nil {
		return err
	}
	return workEvent(tx, w.ID, job, "switch", w.Name+" → "+s.Name)
}

// advance closes the current phase and opens the next one.
func advance(tx *sql.Tx, w *Work, p *Phase, job int64, state, evidence string, checked bool) (string, error) {
	now := store.Now()
	if _, err := tx.Exec("UPDATE work_phases SET state=?,evidence=?,checked=?,job_id=?,finished=? WHERE work_id=? AND pos=?", state, workCut(evidence, 1000), checked, job, now, w.ID, p.Pos); err != nil {
		return "", err
	}
	if err := workEvent(tx, w.ID, job, state, p.Title+": "+evidence); err != nil {
		return "", err
	}
	for _, next := range w.Phases {
		if next.Pos <= p.Pos || next.State != "pending" {
			continue
		}
		if _, err := tx.Exec("UPDATE work_phases SET state='active',job_id=?,started=? WHERE work_id=? AND pos=?", job, now, w.ID, next.Pos); err != nil {
			return "", err
		}
		_, err := tx.Exec("UPDATE works SET status=?,note='',touched=?,updated=? WHERE id=?", Running, job, now, w.ID)
		return " Fase atual: " + next.Name + ", que fecha com " + next.Exit + ".", err
	}
	return closeWork(tx, w, job, Done, "")
}

func closeWork(tx *sql.Tx, w *Work, job int64, status, note string) (string, error) {
	now := store.Now()
	if _, err := tx.Exec("UPDATE works SET status=?,note=?,touched=?,updated=? WHERE id=?", status, note, job, now, w.ID); err != nil {
		return "", err
	}
	if err := workEvent(tx, w.ID, job, "close", status+" "+note); err != nil {
		return "", err
	}
	out := fmt.Sprintf(" Trabalho #%d terminado.", w.ID)
	parent, err := currentWork(tx, w.Conversation, w.Requester)
	if err != nil || parent == nil {
		return out, err
	}
	if p := parent.Active(); p != nil {
		out += fmt.Sprintf(" De volta ao #%d, %s, na fase %s.", parent.ID, parent.Name, p.Name)
	}
	_, err = tx.Exec("UPDATE works SET touched=?,updated=? WHERE id=?", job, now, parent.ID)
	return out, err
}

func workCut(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}
