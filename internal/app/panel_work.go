package app

import (
	"context"
	"database/sql"
	"strings"

	"murilinho/internal/activity"
	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/store"
	"murilinho/internal/works"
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

func workGroup(w *works.Work, running, approval, review bool) string {
	switch {
	case w.Status == works.Done || w.Status == works.Stopped:
		return groupEnded
	case approval || review || w.Status == works.WaitsOwner:
		return groupOwner
	case running:
		return groupGoing
	case w.Status == works.WaitsOther:
		return groupOther
	}
	return groupIdle
}

func workView(tx *sql.Tx, w *works.Work) (Event, error) {
	var running, approval, review bool
	var aid, job int64
	// Only what came after the work started concerns it.
	err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM jobs WHERE conversation=?1 AND id>=?2 AND status IN ('running','pending','retry_wait') AND kind!='system_notice'),
 EXISTS(SELECT 1 FROM jobs WHERE conversation=?1 AND id>=?2 AND status='needs_review'),
 coalesce((SELECT a.id FROM task_authorizations a JOIN jobs j ON j.id=a.job_id WHERE j.conversation=?1 AND j.id>=?2 AND a.status='pending' AND a.expires_at>?3 ORDER BY a.id DESC LIMIT 1),0),
 coalesce((SELECT max(id) FROM jobs WHERE conversation=?1 AND id>=?2 AND kind!='system_notice'),?2)`, w.Conversation, w.Job, store.Now()).Scan(&running, &review, &aid, &job)
	if err != nil {
		return nil, err
	}
	approval = aid != 0
	group := workGroup(w, running, approval, review)
	note := w.Note
	switch {
	case group == groupEnded:
	case approval:
		note = "Uma ação espera a tua aprovação."
	case review:
		note = "Um pedido parou e precisa de revisão."
	}
	done := 0
	phases := []Event{}
	for _, p := range w.Phases {
		if p.State == "done" || p.State == "skipped" {
			done++
		}
		phases = append(phases, Event{"name": p.Name, "title": p.Title, "exit": p.Exit, "state": p.State, "evidence": activity.Text(p.Evidence, 1000), "checked": p.Checked, "started": p.Started, "finished": p.Finished, "rounds": p.Rounds})
	}
	title := w.Title
	if title == "" {
		title = "Trabalho sem título"
	}
	out := Event{"id": w.ID, "title": activity.Text(title, 200), "specialist": w.Name, "group": group, "status": w.Status, "note": activity.Text(note, 600), "parent": w.Parent, "job": job, "requester": w.Requester, "mine": w.Requester == event.Owner, "phases": phases, "done": done, "plan_state": w.PlanState, "created": w.Created, "updated": w.Updated}
	if p := w.Active(); p != nil && group != groupEnded {
		out["phase"] = p.Title
	}
	return out, nil
}

func workViews(tx *sql.Tx, list []*works.Work) ([]Event, error) {
	out := []Event{}
	for _, w := range list {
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
	open, err := works.Open(tx)
	if err != nil {
		return nil, err
	}
	ended, err := works.Ended(tx)
	if err != nil {
		return nil, err
	}
	list, err := workViews(tx, append(open, ended...))
	if err != nil {
		return nil, err
	}
	tx.Rollback()
	for _, w := range list {
		if w["mine"] != true {
			w["requester"] = slackPeople.name(ctx, root, w.Str("requester"))
		}
	}
	return Event{"now": store.Now(), "works": list}, nil
}

func panelWork(ctx context.Context, db *sql.DB, root string, id int64) (Event, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	w, err := works.ByID(tx, id)
	if err != nil {
		return nil, err
	}
	out, err := workView(tx, w)
	if err != nil {
		return nil, err
	}
	plan := Event{}
	if s := w.Plan.Str("resumo"); s != "" {
		plan["summary"] = activity.Text(s, 1500)
	}
	for from, to := range map[string]string{"passos": "steps", "duvidas": "questions", "sem_volta": "irreversible"} {
		var list []string
		for _, s := range base.Strings(w.Plan[from]) {
			list = append(list, activity.Text(s, 700))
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
		e["text"] = activity.Text(e.Str("text"), 1000)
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
		j["title"] = activity.Text(strings.Join(strings.Fields(e.Str("text")), " "), 180)
		if out["permalink"] == nil && panelPermalink(e) != "" {
			out["permalink"] = panelPermalink(e)
		}
	}
	out["jobs"] = jobs
	tx.Rollback()
	if w.Requester != event.Owner {
		out["requester"] = slackPeople.name(ctx, root, w.Requester)
	}
	return out, nil
}
