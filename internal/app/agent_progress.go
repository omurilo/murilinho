package app

import (
	"context"
	"fmt"
	"time"

	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/slack"
	"murilinho/internal/store"
	"murilinho/internal/works"
)

func (w *slackApp) stopAgent(m Event) {
	ts := m.Str("thread_ts")
	stamp := slack.Time(m["event_ts"])
	if !slack.FullTS.MatchString(ts) || stamp < store.Now()-120 || stamp > store.Now()+30 {
		return
	}
	_, _ = w.db.Exec(`INSERT OR IGNORE INTO agent_stops SELECT r.id,? FROM job_runs r JOIN jobs j ON j.id=r.job_id
 WHERE j.conversation=? AND j.kind='request' AND json_extract(j.event,'$.user')=? AND r.started<=? AND r.finished IS NULL AND j.status='running'
 AND NOT EXISTS(SELECT 1 FROM parallel_jobs WHERE job_id=j.id AND state IN ('parallel','consult'))
 AND NOT EXISTS(SELECT 1 FROM go_background WHERE job_id=j.id)`, stamp, event.BotDM+":"+ts, event.Owner, stamp)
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

// agentCard also says who waits in the same thread. The thread status says it
// too, but Slack clears that one whenever the bot posts, and the card stays.
func (r Runtime) agentCard(id, run int64, steps int, conversation, stage string) (Event, string) {
	stage = agentStage(stage)
	plan := r.livePlan(id, run, stage)
	title := fmt.Sprintf("Pedido #%d", id)
	if w := works.Moved(r.DB, id); w != nil {
		title = works.Title(w.Name) + " · " + w.Title
	}
	if steps > 0 {
		unit := "etapas"
		if steps == 1 {
			unit = "etapa"
		}
		title = fmt.Sprintf("%s · %d %s", title, steps, unit)
		stage = fmt.Sprintf("%s · %d %s", stage, steps, unit)
	}
	waiting := r.behind(conversation)
	plan["title"] = title + waiting
	return plan, stage + waiting
}

// One session per foreground DM thread. The durable stop request follows a
// running worker across controller handover, even while it awaits approval.
func (r Runtime) trackAgent(ctx context.Context, j Job, run int64, e Event, cancel context.CancelFunc) func() {
	if !event.FromOwner(e) || e.Str("channel") != event.BotDM || j.Background || j.Parallel || !slack.FullTS.MatchString(event.Thread(e)) || event.AppID == "" {
		return func() {}
	}
	session := Event{"channel_id": event.BotDM, "thread_ts": event.Thread(e)}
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
	title := base.SafeText(e.Str("text"), 65)
	root := event.Thread(e) == e.Str("ts")
	conversation := event.Conversation(e)
	go func() {
		defer close(uiDone)
		if event.PanelOnly() {
			return // the page shows the progress by itself
		}
		call := func(method string, params Event) Event {
			c, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			defer stop()
			out, _ := (slack.Client{Root: r.Root}).Call(c, method, params)
			return out
		}
		session["status"] = "processing"
		call("agents.sessions.setStatus", session)

		defer func() { session["status"] = "active"; call("agents.sessions.setStatus", session) }()
		tick := time.NewTicker(8 * time.Second)
		defer tick.Stop()
		var ts, last string
		for {
			select {
			case <-done:
				if root && j.Reason == "" {
					var generated string
					if r.DB.QueryRow("SELECT coalesce(json_extract(state_json,'$.title'),'') FROM shared_handoffs WHERE job_id=?", j.ID).Scan(&generated) == nil && generated != "" {
						title = base.SafeText(generated, 65)
					}
					if title != "" {
						call("agents.sessions.rename", Event{"channel_id": event.BotDM, "thread_ts": session["thread_ts"], "title": title})
					}
				}
				if ts != "" {
					// The controller delivers the durable answer or review notice separately.
					call("chat.delete", Event{"channel": event.BotDM, "ts": ts})
				}
				return
			case <-tick.C:
				var stage string
				var n int
				if r.DB.QueryRow(`SELECT stage,(SELECT count(*) FROM execution_steps WHERE run_id=?1) FROM job_runs WHERE id=?1 AND finished IS NULL`, run).Scan(&stage, &n) != nil {
					continue
				}
				plan, stage := r.agentCard(j.ID, run, n, conversation, stage)
				if base.JSON(plan) == last {
					continue
				}
				last = base.JSON(plan)
				params := Event{"channel": event.BotDM, "text": stage, "blocks": []Event{plan}}
				if ts == "" {
					params["thread_ts"] = session["thread_ts"]
					ts = call("chat.postMessage", params).Str("ts")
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
