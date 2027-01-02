package app

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"murilinho/internal/approval"
	"murilinho/internal/base"
	"murilinho/internal/engine"
	"murilinho/internal/event"
	"murilinho/internal/review"
	"murilinho/internal/slack"
	"murilinho/internal/store"
)

func agentButton(id, label, value string) Event {
	return Event{"type": "button", "action_id": "agent_" + id, "text": plain(label), "value": value}
}
func section(s string) Event { return Event{"type": "section", "text": plain(s)} }
func heading(s string) Event { return Event{"type": "header", "text": plain(s)} }

func homeView(ctx context.Context, db *sql.DB, root string, read limitReader) (Event, error) {
	quota, err := quotaStatus(ctx, db, root, "", read)
	if err != nil {
		return nil, err
	}
	var blocks []Event
	err = store.Tx(db, func(tx *sql.Tx) error {
		s, err := status(tx)
		if err != nil {
			return err
		}
		var approvals int
		if err = tx.QueryRow("SELECT count(*) FROM task_authorizations WHERE status='pending' AND expires_at>?", store.Now()).Scan(&approvals); err != nil {
			return err
		}
		summary := fmt.Sprintf("%d/%d em execução   ·   %d na fila   ·   %d em revisão   ·   %d aprovações pendentes",
			s.Counts["running"], s.Workers, s.Counts["pending"]+s.Counts["retry_wait"], s.Counts["needs_review"], approvals)
		blocks = []Event{
			heading(event.BotName + " · " + s.Motor), section(summary),
			{"type": "actions", "elements": []Event{
				agentButton("refresh", "Atualizar", "home"), agentButton("pending", "Pendências", "home"),
				agentButton("settings", "Configurações", "home"), agentButton("recent", "Histórico", "home"),
			}},
			heading("Cotas · São Paulo"), section(quota),
		}
		pending, err := homeApprovals(tx)
		if err != nil {
			return err
		}
		blocks = append(blocks, pending...)
		rows, err := tx.QueryContext(ctx, `SELECT j.id,j.status,j.event,coalesce((SELECT stage FROM job_runs WHERE job_id=j.id ORDER BY id DESC LIMIT 1),'')
 FROM jobs j WHERE kind='request' AND json_extract(event,'$.channel')=? AND json_extract(event,'$.user')=?
 AND status IN ('running','needs_review','pending','retry_wait','done') AND parent_id IS NULL
 ORDER BY CASE status WHEN 'running' THEN 0 WHEN 'pending' THEN 1 WHEN 'retry_wait' THEN 2 WHEN 'needs_review' THEN 3 ELSE 4 END,id DESC LIMIT 12`, event.BotDM, event.Owner)
		if err != nil {
			return err
		}
		defer rows.Close()
		blocks = append(blocks, heading("Pedidos na sua DM"))
		for rows.Next() {
			var id int64
			var state, raw, stage string
			if err = rows.Scan(&id, &state, &raw, &stage); err != nil {
				return err
			}
			e := base.Parse(raw)
			if !event.FromOwner(e) || !menuStamp.MatchString(event.Thread(e)) {
				continue
			}
			label := map[string]string{"running": "Em execução", "needs_review": "Revisar", "pending": "Na fila", "retry_wait": "Aguardando cota", "done": "Concluído"}[state]
			if state == "running" && stage != "" {
				label += " · " + agentStage(stage)
			}
			row := section(fmt.Sprintf("#%d · %s\n%s", id, label, base.SafeText(e.Str("text"), 96)))
			row["accessory"] = Event{"type": "button", "action_id": fmt.Sprintf("thread_%d", id), "text": plain("Abrir"), "url": "https://slack.com/archives/" + event.BotDM + "/p" + strings.ReplaceAll(event.Thread(e), ".", "")}
			blocks = append(blocks, row)
		}
		return rows.Err()
	})
	return Event{"type": "home", "blocks": blocks}, err
}

func (w *slackWatcher) publishHome(ctx context.Context) {
	if !w.publishing.CompareAndSwap(false, true) {
		return
	}
	defer w.publishing.Store(false)
	if v, err := homeView(ctx, w.db, w.root, engine.ReadLimits); err == nil {
		_, _ = w.api(ctx, "bot_token", "views.publish", Event{"user_id": event.Owner, "view": v})
	}
}

func screenContext(raw any) Event {
	out := Event{}
	for _, entity := range base.Items(obj(raw)["entities"]) {
		if team := entity.Str("team_id"); team != "" && team != event.Team {
			continue
		}
		v := entity.Str("value")
		switch entity.Str("type") {
		case "slack#/types/channel_id":
			if event.SlackID.MatchString(v) && !out.Has("channel") {
				out["channel"] = v
			}
		case "slack#/types/thread_ts", "slack#/types/message_ts":
			if menuStamp.MatchString(v) && !out.Has("thread_ts") {
				out["thread_ts"] = v
			}
		case "slack#/types/thread", "slack#/types/message":
			ref := obj(entity["value"])
			if ch, ts := ref.Str("channel_id"), ref.Str("thread_ts"); event.SlackID.MatchString(ch) && menuStamp.MatchString(ts) {
				return Event{"channel": ch, "thread_ts": ts}
			}
		case "slack#/types/canvas_id", "slack#/types/list_id":
			if event.SlackID.MatchString(v) {
				out["document"] = v
				out["document_kind"] = strings.TrimSuffix(strings.TrimPrefix(entity.Str("type"), "slack#/types/"), "_id")
			}
		}
	}
	return out
}

func (w *slackWatcher) agentEvent(ctx context.Context, p Event) {
	if event.Team == "" || event.AppID == "" || event.Owner == "" || event.BotDM == "" || p.Str("team_id") != event.Team || p.Str("api_app_id") != event.AppID {
		return
	}
	m := obj(p["event"])
	if m.Str("type") == "app_context_changed" && m.Str("user") == "" {
		for _, authorization := range base.Items(p["authorizations"]) {
			if authorization.Str("user_id") == event.Owner && authorization.Str("team_id") == event.Team && authorization["is_bot"] == false {
				go w.suggest(ctx, screenContext(m["context"]))
				return
			}
		}
	}
	if m.Str("user") != event.Owner {
		return
	}
	switch m.Str("type") {
	case "agent_session_stopped":
		if m.Str("channel") == event.BotDM {
			w.stopAgent(m)
		}
	case "app_home_opened":
		if m.Str("tab") == "home" {
			w.homeUntil.Store(time.Now().Add(5 * time.Minute).Unix())
			go w.publishHome(ctx)
			return
		}
		if m.Str("tab") != "messages" {
			return
		}
		go w.suggest(ctx, screenContext(m["context"]))
	case "app_context_changed":
		go w.suggest(ctx, screenContext(m["context"]))
	}
}
func (w *slackWatcher) suggest(ctx context.Context, screen Event) {
	texts := []string{"fila status", "cota status", "pendências", "ajuda"}
	if ch := screen.Str("channel"); ch != "" && ch != event.BotDM {
		texts = []string{"Resuma a conversa aberta", "Liste pendências da conversa aberta", "Analise o suporte aberto", "Prepare uma resposta para a conversa aberta sem enviar"}
		if strings.HasPrefix(ch, "D") {
			texts = texts[:2]
			texts = append(texts, "Prepare uma resposta para a DM aberta sem enviar")
		}
	}
	if screen.Has("document") {
		name := map[string]string{"list": "lista aberta", "canvas": "canvas aberto"}[screen.Str("document_kind")]
		texts = []string{"Resuma " + name, "Liste decisões e responsáveis neste documento aberto", "Identifique pendências neste documento aberto"}
	} else if ch := screen.Str("channel"); ch != "" && ch != event.BotDM && !strings.HasPrefix(ch, "D") {
		if info, err := w.api(ctx, "bot_token", "conversations.info", Event{"channel": ch}); err == nil {
			channel := obj(info["channel"])
			subject := strings.ToLower(channel.Str("name") + " " + obj(channel["purpose"]).Str("value"))
			switch {
			case strings.Contains(subject, "suporte") || strings.Contains(subject, "incident"):
				texts = []string{"Investigue o suporte aberto", "Resuma o impacto dessa conversa", "Proponha uma resposta para essa thread sem enviar"}
			case strings.Contains(subject, "review") || strings.Contains(subject, "pull-request"):
				texts = []string{"Localize a PR nessa conversa aberta", "Verifique o CI da PR dessa thread", "Resuma as decisões dessa thread"}
			case strings.Contains(subject, "deploy") || strings.Contains(subject, "release"):
				texts = []string{"Qual a versão nessa conversa aberta?", "Resuma os riscos dessa publicação", "Liste os próximos passos dessa thread"}
			}
		}
	}
	var prompts []Event
	for _, s := range texts {
		prompts = append(prompts, Event{"title": s, "message": s})
	}
	_, _ = w.api(ctx, "bot_token", "assistant.threads.setSuggestedPrompts", Event{"channel_id": event.BotDM, "prompts": prompts})
}

// Refresh recently opened views only when the queue or a decision changes.
// The bounded refresh window starts again on every Home visit.
func (w *slackWatcher) homeLoop(ctx context.Context) {
	tick := time.NewTicker(12 * time.Second)
	defer tick.Stop()
	var previous string
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if w.homeUntil.Load() < time.Now().Unix() {
				continue
			}
			var revision string
			if w.db.QueryRowContext(ctx, `SELECT printf('%f/%f/%f/%d',(SELECT max(updated) FROM jobs),(SELECT max(updated) FROM execution_steps),(SELECT max(decided_at) FROM task_authorizations),(SELECT max(id) FROM task_authorizations))`).Scan(&revision) == nil && revision != previous {
				previous = revision
				w.publishHome(ctx)
			}
		}
	}
}

func homeApprovals(tx *sql.Tx) ([]Event, error) {
	rows, err := tx.Query(`SELECT a.id,a.job_id,coalesce(n.response,''),coalesce(json_extract(n.event,'$.delivery_ts'),'') FROM task_authorizations a JOIN jobs n ON n.event_key='notice:approval:'||a.id
 WHERE n.status='done' AND a.status='pending' AND a.scope=? AND a.actor=? AND a.expires_at>? AND n.kind='system_notice' AND json_extract(n.event,'$.approval_view.cut') IS NULL AND json_extract(n.event,'$.channel')=? AND json_extract(n.event,'$.approval_job')=a.job_id
 ORDER BY a.expires_at LIMIT 5`, approval.ToolScope, event.Owner, store.Now(), event.BotDM)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var blocks []Event
	for rows.Next() {
		var id, job int64
		var body, ts string
		if err := rows.Scan(&id, &job, &body, &ts); err != nil {
			return nil, err
		}
		if !menuStamp.MatchString(ts) {
			continue
		}
		if len(blocks) == 0 {
			blocks = append(blocks, heading("Aguardando sua decisão"))
		}
		row := section(fmt.Sprintf("#%d · aprovação %d", job, id))
		row["accessory"] = Event{"type": "button", "action_id": fmt.Sprintf("open_%d", id), "text": plain("Ver pedido"), "url": "https://slack.com/archives/" + event.BotDM + "/p" + strings.ReplaceAll(ts, ".", "")}
		blocks = append(blocks, row)
		if len([]rune(body)) > 2600 || body == "" || base.Sensitive.MatchString(body) {
			continue
		}
		choices := approval.Buttons(body, "", id, false, false)
		actions := choices[len(choices)-1]
		actions["block_id"] = fmt.Sprintf("homeapproval:%d:%s", id, ts)
		for _, button := range base.Items(actions["elements"]) {
			button["action_id"] = "home_" + button.Str("action_id")
		}
		blocks = append(blocks, choices...)
	}
	return blocks, rows.Err()
}

func (w *slackWatcher) homeDecision(ctx context.Context, a Event) {
	if a.Str("type") != "button" || !menuStamp.MatchString(a.Str("action_ts")) {
		return
	}
	age := store.Now() - slack.Time(a["action_ts"])
	if age > 120 || age < -30 {
		return
	}
	parts := strings.Split(a.Str("block_id"), ":")
	if len(parts) != 3 || parts[0] != "homeapproval" || parts[1] != a.Str("value") || !menuStamp.MatchString(parts[2]) {
		return
	}
	action := map[string]string{"home_approval_grant": "grant", "home_approval_deny": "deny"}[a.Str("action_id")]
	if action == "" {
		return
	}
	_ = store.Tx(w.db, func(tx *sql.Tx) error {
		var id, job, run int64
		err := tx.QueryRowContext(ctx, `SELECT a.id,a.job_id,a.provider_run_id FROM task_authorizations a JOIN jobs n ON n.event_key='notice:approval:'||a.id
 WHERE a.id=? AND a.scope=? AND a.actor=? AND a.status='pending' AND a.expires_at>? AND n.status='done' AND n.kind='system_notice' AND json_extract(n.event,'$.approval_view.cut') IS NULL
 AND json_extract(n.event,'$.delivery_ts')=? AND json_extract(n.event,'$.channel')=? AND json_extract(n.event,'$.approval_job')=a.job_id
 AND length(n.response) BETWEEN 1 AND 2600`, parts[1], approval.ToolScope, event.Owner, store.Now(), parts[2], event.BotDM).Scan(&id, &job, &run)
		if err != nil || !approval.Active(tx, job, run) {
			return err
		}
		_, err = review.Decide(tx, event.Owner, job, id, action, "slack", "home:"+a.Str("action_ts"))
		return err
	})
	if w.api != nil {
		go w.publishHome(ctx)
	}
}
