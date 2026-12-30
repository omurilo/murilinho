package main

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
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
	err = transaction(db, func(tx *sql.Tx) error {
		s, err := status(tx)
		if err != nil {
			return err
		}
		var approvals int
		if err = tx.QueryRow("SELECT count(*) FROM task_authorizations WHERE status='pending' AND expires_at>?", unixNow()).Scan(&approvals); err != nil {
			return err
		}
		summary := fmt.Sprintf("%d/%d em execução   ·   %d na fila   ·   %d em revisão   ·   %d aprovações pendentes",
			s.Counts["running"], s.Workers, s.Counts["pending"]+s.Counts["retry_wait"], s.Counts["needs_review"], approvals)
		blocks = []Event{
			heading(agentName + " · " + s.Motor), section(summary),
			{"type": "actions", "elements": []Event{
				agentButton("refresh", "Atualizar", "home"), agentButton("pending", "Pendências", "home"),
				agentButton("settings", "Configurações", "home"), agentButton("recent", "Histórico", "home"),
			}},
			heading("Cotas · São Paulo"), section(quota),
		}
		rows, err := tx.QueryContext(ctx, `SELECT j.id,j.status,j.event,coalesce((SELECT stage FROM job_runs WHERE job_id=j.id ORDER BY id DESC LIMIT 1),'')
 FROM jobs j WHERE kind='request' AND json_extract(event,'$.channel')=? AND json_extract(event,'$.user')=?
 AND status IN ('running','needs_review','pending','retry_wait','done') AND parent_id IS NULL
 ORDER BY CASE status WHEN 'running' THEN 0 WHEN 'pending' THEN 1 WHEN 'retry_wait' THEN 2 WHEN 'needs_review' THEN 3 ELSE 4 END,id DESC LIMIT 12`, botDM, owner)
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
			e := panelDecode(raw)
			if !slackOwnerRequest(e) || !menuStamp.MatchString(e.thread()) {
				continue
			}
			label := map[string]string{"running": "Em execução", "needs_review": "Revisar", "pending": "Na fila", "retry_wait": "Aguardando cota", "done": "Concluído"}[state]
			if state == "running" && stage != "" {
				label += " · " + agentStage(stage)
			}
			row := section(fmt.Sprintf("#%d · %s\n%s", id, label, safeText(e.str("text"), 96)))
			row["accessory"] = Event{"type": "button", "action_id": fmt.Sprintf("thread_%d", id), "text": plain("Abrir"), "url": "https://slack.com/archives/" + botDM + "/p" + strings.ReplaceAll(e.thread(), ".", "")}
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
	if v, err := homeView(ctx, w.db, w.root, readLimits); err == nil {
		_, _ = w.api(ctx, "bot_token", "views.publish", Event{"user_id": owner, "view": v})
	}
}

func screenContext(raw any) Event {
	out := Event{}
	for _, entity := range slackItems(obj(raw)["entities"]) {
		if team := entity.str("team_id"); team != "" && team != slackTeam {
			continue
		}
		v := entity.str("value")
		switch entity.str("type") {
		case "slack#/types/channel_id":
			if slackID.MatchString(v) && !out.has("channel") {
				out["channel"] = v
			}
		case "slack#/types/thread_ts", "slack#/types/message_ts":
			if menuStamp.MatchString(v) && !out.has("thread_ts") {
				out["thread_ts"] = v
			}
		case "slack#/types/thread", "slack#/types/message":
			ref := obj(entity["value"])
			if ch, ts := ref.str("channel_id"), ref.str("thread_ts"); slackID.MatchString(ch) && menuStamp.MatchString(ts) {
				return Event{"channel": ch, "thread_ts": ts}
			}
		case "slack#/types/canvas_id", "slack#/types/list_id":
			if slackID.MatchString(v) {
				out["document"] = v
			}
		}
	}
	return out
}

func (w *slackWatcher) agentEvent(ctx context.Context, p Event) {
	if slackTeam == "" || botAppID == "" || owner == "" || botDM == "" || p.str("team_id") != slackTeam || p.str("api_app_id") != botAppID {
		return
	}
	m := obj(p["event"])
	if m.str("type") == "app_context_changed" && m.str("user") == "" {
		for _, authorization := range slackItems(p["authorizations"]) {
			if authorization.str("user_id") == owner && authorization.str("team_id") == slackTeam && authorization["is_bot"] == false {
				go w.suggest(ctx, screenContext(m["context"]))
				return
			}
		}
	}
	if m.str("user") != owner {
		return
	}
	switch m.str("type") {
	case "agent_session_stopped":
		if m.str("channel") == botDM {
			w.stopAgent(m)
		}
	case "app_home_opened":
		if m.str("tab") == "home" {
			go w.publishHome(ctx)
			return
		}
		if m.str("tab") != "messages" {
			return
		}
		go w.suggest(ctx, screenContext(m["context"]))
	case "app_context_changed":
		go w.suggest(ctx, screenContext(m["context"]))
	}
}
func (w *slackWatcher) suggest(ctx context.Context, screen Event) {
	texts := []string{"fila status", "cota status", "pendências", "ajuda"}
	if ch := screen.str("channel"); ch != "" && ch != botDM {
		texts = []string{"Resuma a conversa aberta", "Liste pendências da conversa aberta", "Analise o suporte aberto", "Prepare uma resposta para a conversa aberta sem enviar"}
		if strings.HasPrefix(ch, "D") {
			texts = texts[:2]
			texts = append(texts, "Prepare uma resposta para a DM aberta sem enviar")
		}
	}
	var prompts []Event
	for _, s := range texts {
		prompts = append(prompts, Event{"title": s, "message": s})
	}
	_, _ = w.api(ctx, "bot_token", "assistant.threads.setSuggestedPrompts", Event{"channel_id": botDM, "prompts": prompts})
}
