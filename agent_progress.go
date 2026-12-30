package main

import (
	"context"
	"fmt"
	"time"
)

func (w *slackWatcher) stopAgent(m Event) {
	ts := m.str("thread_ts")
	stamp := slackTime(m["event_ts"])
	if !menuStamp.MatchString(ts) || stamp < unixNow()-120 || stamp > unixNow()+30 {
		return
	}
	_, _ = w.db.Exec(`INSERT OR IGNORE INTO agent_stops SELECT r.id,? FROM job_runs r JOIN jobs j ON j.id=r.job_id
 WHERE j.conversation=? AND j.kind='request' AND json_extract(j.event,'$.user')=? AND r.started<=? AND r.finished IS NULL AND j.status='running'
 AND NOT EXISTS(SELECT 1 FROM parallel_jobs WHERE job_id=j.id AND state='parallel')
 AND NOT EXISTS(SELECT 1 FROM go_background WHERE job_id=j.id)`, stamp, botDM+":"+ts, owner, stamp)
}

// Job stages can include command arguments. Only display known labels.
func agentStage(stage string) string {
	switch stage {
	case "Lendo contexto", "Baixando anexos", "Sessão conectada", "Executando IA", "Aguardando aprovação":
		return stage
	}
	return "Executando o pedido"
}
func agentPlan(id int64, stage string) Event {
	tasks := []Event{{"task_id": "context", "title": "Ler contexto", "status": "complete"}, {"task_id": "work", "title": stage, "status": "in_progress"}}
	if stage == "Lendo contexto" {
		tasks = tasks[:1]
		tasks[0]["status"] = "in_progress"
	}
	tasks = append(tasks, Event{"task_id": "reply", "title": "Preparar resposta", "status": "pending"})
	return Event{"type": "plan", "title": fmt.Sprintf("Pedido #%d", id), "tasks": tasks}
}

// One session per foreground DM thread. The durable stop request follows a
// running worker across controller handover, even while it awaits approval.
func (r Runtime) trackAgent(ctx context.Context, j Job, run int64, e Event, cancel context.CancelFunc) func() {
	if !slackOwnerRequest(e) || e.str("channel") != botDM || j.Background || j.Parallel || !menuStamp.MatchString(e.thread()) || botAppID == "" {
		return func() {}
	}
	session := Event{"channel_id": botDM, "thread_ts": e.thread()}
	done := make(chan struct{})
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-tick.C:
				var stop int
				if r.DB.QueryRow("SELECT 1 FROM agent_stops WHERE run=?", run).Scan(&stop) == nil {
					cancel()
					return
				}
			}
		}
	}()
	uiDone := make(chan struct{})
	title := safeText(e.str("text"), 65)
	root := e.thread() == e.str("ts")
	go func() {
		defer close(uiDone)
		call := func(method string, params Event) Event {
			c, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			defer stop()
			out, _ := (Slack{Root: r.Root}).Call(c, method, params)
			return out
		}
		session["status"] = "processing"
		call("agents.sessions.setStatus", session)
		if root && title != "" && j.Reason == "" {
			call("assistant.threads.setTitle", Event{"channel_id": botDM, "thread_ts": session["thread_ts"], "title": title})
		}
		defer func() { session["status"] = "active"; call("agents.sessions.setStatus", session) }()
		tick := time.NewTicker(8 * time.Second)
		defer tick.Stop()
		var ts, last string
		for {
			select {
			case <-done:
				if ts != "" {
					var state, outcome string
					_ = r.DB.QueryRow("SELECT status,coalesce((SELECT outcome FROM review_outcomes WHERE job_id=?1),'') FROM jobs WHERE id=?1", j.ID).Scan(&state, &outcome)
					label := "Execução interrompida · confira o pedido"
					if state == "retry_wait" {
						label = "Aguardando cota"
					} else if panelIn(state, "ready", "sending", "done") {
						label = "Resposta preparada"
						if panelIn(outcome, "blocked", "needs_review") {
							label = "Revisão necessária"
						}
					}
					text := fmt.Sprintf("Pedido #%d · %s", j.ID, label)
					call("chat.update", Event{"channel": botDM, "ts": ts, "text": text, "blocks": []Event{section(text)}})
				}
				return
			case <-tick.C:
				var stage string
				var n int
				if r.DB.QueryRow(`SELECT stage,(SELECT count(*) FROM execution_steps WHERE run_id=?1) FROM job_runs WHERE id=?1 AND finished IS NULL`, run).Scan(&stage, &n) != nil {
					continue
				}
				stage = agentStage(stage)
				if n > 0 {
					stage = fmt.Sprintf("%s · %d etapas registradas", stage, n)
				}
				if stage == last {
					continue
				}
				last = stage
				params := Event{"channel": botDM, "text": stage, "blocks": []Event{agentPlan(j.ID, safeText(stage, 100))}}
				if ts == "" {
					params["thread_ts"] = session["thread_ts"]
					ts = call("chat.postMessage", params).str("ts")
					if ts == "" {
						<-done
						return
					}
				} else {
					params["ts"] = ts
					call("chat.update", params)
				}
			}
		}
	}()
	return func() { close(done); <-closed; <-uiDone }
}
