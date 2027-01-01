package app

import (
	"context"
	"database/sql"
	"strings"

	"murilinho/internal/base"
	"murilinho/internal/store"
)

// The panel shows works, not only messages: what waits for the owner comes
// first, then what moves, what waits for others and what stopped by itself.
const (
	groupOwner = "owner"
	groupGoing = "going"
	groupOther = "other"
	groupIdle  = "idle"
	groupEnded = "ended"
)

func workGroup(w *work, running, approval, review bool) string {
	switch {
	case w.status == workDone || w.status == workStopped:
		return groupEnded
	case approval || review || w.status == workOwner:
		return groupOwner
	case running:
		return groupGoing
	case w.status == workOther:
		return groupOther
	}
	return groupIdle
}

func workView(tx *sql.Tx, w *work) (Event, error) {
	var running, approval, review bool
	var aid, job int64
	// Only what came after the work started concerns it.
	err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM jobs WHERE conversation=?1 AND id>=?2 AND status IN ('running','pending','retry_wait') AND kind!='system_notice'),
 EXISTS(SELECT 1 FROM jobs WHERE conversation=?1 AND id>=?2 AND status='needs_review'),
 coalesce((SELECT a.id FROM task_authorizations a JOIN jobs j ON j.id=a.job_id WHERE j.conversation=?1 AND j.id>=?2 AND a.status='pending' AND a.expires_at>?3 ORDER BY a.id DESC LIMIT 1),0),
 coalesce((SELECT max(id) FROM jobs WHERE conversation=?1 AND id>=?2 AND kind!='system_notice'),?2)`, w.conversation, w.job, store.Now()).Scan(&running, &review, &aid, &job)
	if err != nil {
		return nil, err
	}
	approval = aid != 0
	group := workGroup(w, running, approval, review)
	note := w.note
	switch {
	case group == groupEnded:
	case approval:
		note = "Uma ação espera a tua aprovação."
	case review:
		note = "Um pedido parou e precisa de revisão."
	}
	done := 0
	phases := []Event{}
	for _, p := range w.phases {
		if p.state == "done" || p.state == "skipped" {
			done++
		}
		phases = append(phases, Event{"name": p.name, "title": p.title, "exit": p.exit, "state": p.state, "evidence": panelText(p.evidence, 1000), "checked": p.checked, "started": p.started, "finished": p.finished, "rounds": p.rounds})
	}
	title := w.title
	if title == "" {
		title = "Trabalho sem título"
	}
	out := Event{"id": w.id, "title": panelText(title, 200), "specialist": w.name, "group": group, "status": w.status, "note": panelText(note, 600), "parent": w.parent, "job": job, "requester": w.requester, "mine": w.requester == owner, "phases": phases, "done": done, "plan_state": w.planState, "created": w.created, "updated": w.updated}
	if p := w.active(); p != nil && group != groupEnded {
		out["phase"] = p.title
	}
	return out, nil
}

func listWorks(tx *sql.Tx, where string, args ...any) ([]Event, error) {
	rows, err := store.Rows(tx, "SELECT id FROM works "+where, args...)
	if err != nil {
		return nil, err
	}
	out := []Event{}
	for _, r := range rows {
		w, err := readWork(tx, "WHERE id=?", store.Int(r["id"]))
		if err != nil {
			return nil, err
		}
		v, err := workView(tx, w)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

// panelWorks lists the open works and the latest finished ones.
func panelWorks(ctx context.Context, db *sql.DB, root string) (Event, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	open, err := listWorks(tx, "WHERE status NOT IN ('done','stopped') ORDER BY updated DESC LIMIT 100")
	if err != nil {
		return nil, err
	}
	ended, err := listWorks(tx, "WHERE status IN ('done','stopped') ORDER BY updated DESC LIMIT 40")
	if err != nil {
		return nil, err
	}
	tx.Rollback()
	works := append(open, ended...)
	for _, w := range works {
		if w["mine"] != true {
			w["requester"] = slackPeople.name(ctx, root, w.Str("requester"))
		}
	}
	return Event{"now": store.Now(), "works": works}, nil
}

func panelWork(ctx context.Context, db *sql.DB, root string, id int64) (Event, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	w, err := readWork(tx, "WHERE id=?", id)
	if err != nil {
		return nil, err
	}
	out, err := workView(tx, w)
	if err != nil {
		return nil, err
	}
	plan := Event{}
	if s := w.plan.Str("resumo"); s != "" {
		plan["summary"] = panelText(s, 1500)
	}
	for from, to := range map[string]string{"passos": "steps", "duvidas": "questions", "sem_volta": "irreversible"} {
		var list []string
		for _, s := range base.Strings(w.plan[from]) {
			list = append(list, panelText(s, 700))
		}
		if len(list) > 0 {
			plan[to] = list
		}
	}
	out["plan"] = plan
	events, err := store.Rows(tx, "SELECT at,job_id,kind,text FROM work_events WHERE work_id=? AND kind NOT LIKE 'caution_%' ORDER BY id DESC LIMIT 120", id)
	if err != nil {
		return nil, err
	}
	for _, e := range events {
		e["text"] = panelText(e.Str("text"), 1000)
	}
	out["events"] = events
	jobs, err := store.Rows(tx, `SELECT j.id,j.status,j.created,j.event,(SELECT count(*) FROM execution_steps s WHERE s.job_id=j.id) steps,
 (SELECT sum(r.finished-r.started) FROM job_runs r WHERE r.job_id=j.id) seconds
 FROM jobs j WHERE j.id IN (SELECT job_id FROM work_events WHERE work_id=?) ORDER BY j.id DESC LIMIT 60`, id)
	if err != nil {
		return nil, err
	}
	for _, j := range jobs {
		e := base.Parse(j.Str("event"))
		delete(j, "event")
		j["title"] = panelText(strings.Join(strings.Fields(e.Str("text")), " "), 180)
		if out["permalink"] == nil && panelPermalink(e) != "" {
			out["permalink"] = panelPermalink(e)
		}
	}
	out["jobs"] = jobs
	tx.Rollback()
	if w.requester != owner {
		out["requester"] = slackPeople.name(ctx, root, w.requester)
	}
	return out, nil
}
