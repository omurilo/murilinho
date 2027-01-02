package panel

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"sync"
	"time"

	"murilinho/internal/activity"
	"murilinho/internal/approval"
	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/store"
)

// Everything here comes from what the controller already records. Money stays
// out: the cost the engines report adds up the whole session on each run.
func percentile(sorted []float64, p float64) any {
	if len(sorted) == 0 {
		return nil
	}
	return sorted[min(len(sorted)-1, int(p*float64(len(sorted))))]
}

func dayOf(at float64) string { return time.Unix(int64(at), 0).Format("2006-01-02") }

// metricsCache spares the database of a page left open.
type metricsCache struct {
	mu   sync.Mutex
	kept map[int]Event
}

func (c *metricsCache) get(ctx context.Context, db *sql.DB, days int, now time.Time) (Event, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if m := c.kept[days]; m != nil && float64(now.Unix())-m["now"].(float64) < 60 {
		return m, nil
	}
	m, err := Metrics(ctx, db, days, now)
	if err == nil {
		c.kept[days] = m
	}
	return m, err
}

// Metrics counts what happened in the last days.
func Metrics(ctx context.Context, db *sql.DB, days int, now time.Time) (Event, error) {
	if !base.In(fmt.Sprint(days), "7", "14", "30", "90") {
		return nil, approval.Refused("Período inválido.")
	}
	first := time.Date(now.Year(), now.Month(), now.Day()-days+1, 0, 0, 0, 0, now.Location())
	from := float64(first.Unix())
	before := float64(first.AddDate(0, 0, -days).Unix())
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	series := []Event{}
	byDay := map[string]Event{}
	for i := range days {
		day := first.AddDate(0, 0, i).Format("2006-01-02")
		e := Event{"day": day, "requests": 0, "asked": 0, "released": 0, "output": 0}
		byDay[day], series = e, append(series, e)
	}
	add := func(at float64, key string, n int) {
		if e := byDay[dayOf(at)]; e != nil {
			e[key] = e[key].(int) + n
		}
	}

	// Requests: how many, how long they took and how long they waited.
	rows, err := store.Rows(tx, `SELECT j.id,j.created,j.status,coalesce(j.motor,'') motor,coalesce(j.model,'') model,json_extract(j.event,'$.user') who,
 (SELECT min(started) FROM job_runs r WHERE r.job_id=j.id) began,
 (SELECT sum(finished-started) FROM job_runs r WHERE r.job_id=j.id) seconds,
 (SELECT sum(json_extract(usage_json,'$.output_tokens')) FROM job_runs r WHERE r.job_id=j.id) output,
 EXISTS(SELECT 1 FROM task_authorizations a WHERE a.job_id=j.id) asked,
 EXISTS(SELECT 1 FROM review_audit v WHERE v.job_id=j.id) reviewed
 FROM jobs j WHERE j.created>=? AND j.kind IN ('request','bot_dm','bot_mention') AND EXISTS(SELECT 1 FROM job_runs r WHERE r.job_id=j.id) ORDER BY j.id`, from)
	if err != nil {
		return nil, err
	}
	var took, waited []float64
	alone, reviewed, others := 0, 0, 0
	type group struct {
		count, output int
		took          []float64
	}
	models := map[string]*group{}
	for _, r := range rows {
		created := store.Float(r["created"])
		add(created, "requests", 1)
		add(created, "output", int(store.Float(r["output"])))
		if store.Float(r["asked"]) == 0 {
			alone++
		}
		if store.Float(r["reviewed"]) != 0 {
			reviewed++
		}
		if r.Str("who") != event.Owner {
			others++
		}
		if b := store.Float(r["began"]); b >= created {
			waited = append(waited, b-created)
		}
		name := r.Str("motor")
		if m := r.Str("model"); m != "" {
			name += " · " + m
		}
		g := models[name]
		if g == nil {
			g = &group{}
			models[name] = g
		}
		g.count++
		g.output += int(store.Float(r["output"]))
		if s := store.Float(r["seconds"]); s > 0 && r.Str("status") == "done" {
			took, g.took = append(took, s), append(g.took, s)
		}
	}
	sort.Float64s(took)
	sort.Float64s(waited)
	byModel := []Event{}
	for name, g := range models {
		sort.Float64s(g.took)
		byModel = append(byModel, Event{"name": name, "count": g.count, "output": g.output, "median": percentile(g.took, .5)})
	}
	sort.Slice(byModel, func(i, j int) bool { return byModel[i]["count"].(int) > byModel[j]["count"].(int) })

	// Approvals: what reached the owner, and how long the answer took.
	approvals, err := store.Rows(tx, "SELECT status,source,created,decided_at FROM task_authorizations WHERE scope=? AND created>=?", approval.ToolScope, from)
	if err != nil {
		return nil, err
	}
	var answer []float64
	state := map[string]int{"approved": 0, "denied": 0, "expired": 0}
	for _, a := range approvals {
		add(store.Float(a["created"]), "asked", 1)
		switch {
		case base.In(a.Str("status"), "consumed", "granted"):
			state["approved"]++
		case a.Str("status") == "denied":
			state["denied"]++
		case a.Str("status") == "expired":
			state["expired"]++
		}
		// The controller closes some by itself. That is nobody's answer.
		if d := store.Float(a["decided_at"]); d > 0 && a.Str("source") != "provider" {
			answer = append(answer, d-store.Float(a["created"]))
		}
	}
	sort.Float64s(answer)
	gate, err := store.Rows(tx, "SELECT verdict,count(*) n FROM gate_decisions WHERE at>=? GROUP BY verdict ORDER BY n DESC", from)
	if err != nil {
		return nil, err
	}
	released, err := store.Rows(tx, "SELECT at FROM gate_decisions WHERE at>=? AND verdict IN ('safe','asked')", from)
	if err != nil {
		return nil, err
	}
	for _, r := range released {
		add(store.Float(r["at"]), "released", 1)
	}
	var lastRequests, lastAsked int
	if err = tx.QueryRow(`SELECT (SELECT count(*) FROM jobs j WHERE j.created>=?1 AND j.created<?2 AND j.kind IN ('request','bot_dm','bot_mention') AND EXISTS(SELECT 1 FROM job_runs r WHERE r.job_id=j.id)),
 (SELECT count(*) FROM task_authorizations WHERE scope=?3 AND created>=?1 AND created<?2)`, before, from, approval.ToolScope).Scan(&lastRequests, &lastAsked); err != nil {
		return nil, err
	}

	causes, err := store.Rows(tx, "SELECT last_error cause,count(*) n FROM job_reviews WHERE coalesce(last_error,'')!='' AND job_id IN (SELECT id FROM jobs WHERE created>=?) GROUP BY 1 ORDER BY n DESC LIMIT 8", from)
	if err != nil {
		return nil, err
	}
	threads, err := store.Rows(tx, `SELECT j.conversation,count(DISTINCT j.id) n,sum(r.finished-r.started) seconds,max(j.id) job,
 coalesce((SELECT json_extract(state_json,'$.title') FROM shared_handoffs h WHERE h.conversation=j.conversation),'') title,
 coalesce((SELECT json_extract(state_json,'$.objective') FROM shared_handoffs h WHERE h.conversation=j.conversation),'') objective
 FROM jobs j JOIN job_runs r ON r.job_id=j.id WHERE j.created>=? AND j.kind='request' AND r.finished IS NOT NULL GROUP BY 1 ORDER BY seconds DESC LIMIT 8`, from)
	if err != nil {
		return nil, err
	}
	for _, t := range threads {
		if t.Str("title") == "" {
			t["title"] = t["objective"]
		}
		t["title"] = activity.Text(t.Str("title"), 120)
		delete(t, "objective")
		delete(t, "conversation")
	}
	feedback, err := store.Rows(tx, "SELECT rating,count(*) n FROM agent_feedback WHERE stamp>=? GROUP BY rating", from)
	if err != nil {
		return nil, err
	}
	specialists, phases, plans, err := workMetrics(tx, from)
	if err != nil {
		return nil, err
	}
	return Event{"now": float64(now.Unix()), "days": days, "since": from, "series": series,
		"requests":  Event{"total": len(rows), "previous": lastRequests, "without_asking": alone, "reviewed": reviewed, "delegated": others, "median": percentile(took, .5), "p90": percentile(took, .9), "wait_median": percentile(waited, .5), "wait_p90": percentile(waited, .9)},
		"approvals": Event{"total": len(approvals), "previous": lastAsked, "approved": state["approved"], "denied": state["denied"], "expired": state["expired"], "answer_median": percentile(answer, .5)},
		"gate":      gate, "models": byModel, "causes": causes, "threads": threads, "feedback": feedback, "specialists": specialists, "phases": phases, "plans": plans}, nil
}

func workMetrics(tx *sql.Tx, from float64) (specialists, phases []Event, plans Event, err error) {
	if specialists, err = store.Rows(tx, `SELECT specialist name,count(*) n,sum(status='done') done,sum(status='stopped') stopped,
 avg(CASE WHEN status='done' THEN updated-created END) seconds,
 sum((SELECT coalesce(sum(rounds),0) FROM work_phases p WHERE p.work_id=works.id)) rounds
 FROM works WHERE created>=? GROUP BY specialist ORDER BY n DESC`, from); err != nil {
		return
	}
	if phases, err = store.Rows(tx, `SELECT w.specialist,p.title,avg(p.finished-p.started) seconds,count(*) n FROM work_phases p JOIN works w ON w.id=p.work_id
 WHERE w.created>=? AND p.state='done' AND p.finished>=p.started AND p.started>0 GROUP BY 1,2 ORDER BY w.specialist,min(p.pos)`, from); err != nil {
		return
	}
	var direct, asked, same, changed int
	err = tx.QueryRow(`SELECT coalesce(sum(plan_state='guide'),0),coalesce(sum(plan_state='asked'),0),coalesce(sum(plan_state='approved'),0),coalesce(sum(plan_state='changed'),0) FROM works WHERE created>=?`, from).Scan(&direct, &asked, &same, &changed)
	return specialists, phases, Event{"direct": direct, "waiting": asked, "approved": same, "changed": changed}, err
}
