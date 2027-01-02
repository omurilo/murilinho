package app

import (
	"context"
	"database/sql"
	"strconv"

	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/gate"
	"murilinho/internal/slack"
	"murilinho/internal/store"
)

// Slack refuses the whole message when a confirmation passes 300 characters.
const talkConfirm = "Daqui para frente, esta conversa roda sem perguntar: edições, comandos, push em branch de trabalho e PRs. Continuam perguntando: merge, push na main, deploy, mudança em cluster ou nuvem, credenciais e mensagens."

func approvalBlocks(text, target string, aid int64, whole, own bool) []Event {
	plain := func(s string) Event { return Event{"type": "plain_text", "text": s, "emoji": false} }
	value := strconv.FormatInt(aid, 10)
	button := func(action, label, style string) Event {
		return Event{"type": "button", "action_id": "approval_" + action, "text": plain(label), "value": value, "style": style}
	}
	grant := button("grant", "Liberar uma vez", "primary")
	grant["confirm"] = Event{"title": plain("Confirmar aprovação"), "text": plain("Conferiu a ação #" + value + "? A permissão vale só para esta execução."), "confirm": plain("Liberar"), "deny": plain("Voltar")}
	run := button("run", "Liberar o pedido todo", "")
	delete(run, "style")
	run["confirm"] = Event{"title": plain("Liberar o pedido todo"), "text": plain("As próximas ações deste pedido rodam sem perguntar até ele terminar, inclusive gravações. Mensagens em seu nome e ações que parecem acessar credenciais continuam perguntando."), "confirm": plain("Liberar tudo"), "deny": plain("Voltar")}
	talk := button("talk", "Liberar a conversa", "")
	delete(talk, "style")
	talk["confirm"] = Event{"title": plain("Liberar a conversa"), "text": plain(talkConfirm), "confirm": plain("Liberar conversa"), "deny": plain("Voltar")}
	out := []Event{{"type": "section", "text": plain(text)}}
	if target != "" {
		out = append(out, Event{"type": "section", "text": Event{"type": "mrkdwn", "text": target}})
	}
	choices := []Event{grant, run, talk, button("deny", "Bloquear", "danger")}
	if !whole {
		// A reader never releases a whole request.
		choices = []Event{grant, choices[3]}
	} else if !own || target != "" {
		// A conversation release never covers messages or another person's request.
		choices = []Event{grant, run, choices[3]}
	}
	return append(out, Event{"type": "actions", "block_id": "approval_" + value, "elements": choices})
}

// Receives only interactive envelopes from the authenticated Socket Mode
// connection. Never persist the payload, trigger_id or response_url.
func ownerButton(p Event) Event {
	a, user := slackButton(p)
	if user != event.Owner || !event.OwnerHome(base.Map(p["channel"]).Str("id")) {
		return nil
	}
	return a
}

// slackButton returns a fresh click on one of the bot's own messages and who
// clicked. The caller decides whether that person may act.
func slackButton(p Event) (Event, string) {
	user, team, channel := base.Map(p["user"]), base.Map(p["team"]), base.Map(p["channel"])
	box, msg := base.Map(p["container"]), base.Map(p["message"])
	ts := box.Str("message_ts")
	actions := base.Items(p["actions"])
	if event.Owner == "" || event.BotDM == "" || event.AppID == "" || event.Team == "" || event.BotUser == "" ||
		p.Str("type") != "block_actions" || p.Str("api_app_id") != event.AppID || team.Str("id") != event.Team || !event.SlackID.MatchString(user.Str("id")) ||
		channel.Str("id") == "" || box.Str("channel_id") != channel.Str("id") || box.Str("type") != "message" || ts == "" || msg.Str("ts") != ts || msg.Str("user") != event.BotUser ||
		len(actions) != 1 || actions[0].Str("type") != "button" {
		return nil, ""
	}
	a := actions[0]
	age := store.Now() - slack.Time(a["action_ts"])
	if !(age >= -30 && age <= 120) {
		return nil, ""
	}
	return a, user.Str("id")
}
func nativeClick(ctx context.Context, db *sql.DB, p Event) Event {
	a, user := slackButton(p)
	if a == nil || db == nil || user == event.Owner && !event.OwnerHome(base.Map(p["channel"]).Str("id")) {
		return nil
	}
	ts := base.Map(p["container"]).Str("message_ts")
	action := map[string]string{"approval_grant": "grant", "approval_run": "grant", "approval_talk": "grant", "approval_deny": "deny"}[a.Str("action_id")]
	v := a.Str("value")
	aid, err := strconv.ParseInt(v, 10, 64)
	if err != nil || aid <= 0 || strconv.FormatInt(aid, 10) != v || action == "" || a.Str("block_id") != "approval_"+v {
		return nil
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil
	}
	defer tx.Rollback()
	var job, run int64
	err = tx.QueryRowContext(ctx, `SELECT a.job_id,a.provider_run_id FROM task_authorizations a JOIN jobs n
 ON n.event_key='notice:approval:'||a.id AND n.kind='system_notice' AND n.status='done'
 WHERE a.id=? AND a.scope=? AND a.status='pending' AND a.expires_at>?
 AND json_extract(n.event,'$.delivery_ts')=? AND json_extract(n.event,'$.approval_job')=a.job_id
 AND json_extract(n.event,'$.channel')=?
 AND a.actor=?6 AND coalesce(json_extract(n.event,'$.approver'),?7)=?6`, aid, nativeScope, store.Now(), ts, base.Map(p["channel"]).Str("id"), user, event.Owner).Scan(&job, &run)
	if err != nil || !activeGrant(tx, job, run) {
		return nil
	}
	source := "slack"
	if a.Str("action_id") == "approval_run" {
		if user != event.Owner {
			return nil
		}
		source = runSource
	}
	if a.Str("action_id") == "approval_talk" {
		var key string
		var raw string
		if user != event.Owner || tx.QueryRow("SELECT coalesce(conversation,''),event FROM jobs WHERE id=?", job).Scan(&key, &raw) != nil || key == "" || !panelOwner(base.Parse(raw)) {
			return nil
		}
		var held string
		if tx.QueryRow("SELECT coalesce(json_extract(event,'$.approval_held'),'') FROM jobs WHERE event_key='notice:approval:'||?", aid).Scan(&held) != nil || held == "fixed" {
			return nil
		}
		if held == "cluster" {
			if gate.TalkUntil(tx, key) == 0 {
				return nil
			}
			err = gate.ReleaseCluster(tx, key)
		} else {
			err = gate.ReleaseTalk(tx, key)
		}
		if err != nil {
			return nil
		}
		source = talkSource
	}
	if _, err = decideGrantAs(tx, user, job, aid, action, source, "button:"+v+":"+ts); err != nil || tx.Commit() != nil {
		return nil
	}
	state := map[string]string{"grant": "granted", "deny": "denied"}[action]
	_, update := settled(base.Map(p["channel"]).Str("id"), ts, state, source, job, aid)
	return update
}
