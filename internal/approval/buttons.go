package approval

import (
	"strconv"
	"strings"

	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/slack"
	"murilinho/internal/store"
)

// TalkSource marks an approval given by releasing the conversation.
const TalkSource = "slack-talk"

// Slack refuses the whole message when a confirmation passes 300 characters.
const talkConfirm = "Daqui para frente, esta conversa roda sem perguntar: edições, comandos, push em branch de trabalho e PRs. Continuam perguntando: merge, push na main, deploy, mudança em cluster ou nuvem, credenciais e mensagens."

// Buttons is the plain layout, with the choices that the owner has.
func Buttons(text, target string, aid int64, whole, own bool) []Event {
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

// heldNote explains an approval in a conversation already released.
func heldNote(held []string) string {
	if len(held) == 0 {
		return "A conversa está liberada, mas a avaliação deste comando ficou em dúvida."
	}
	return "A conversa está liberada, mas isto pergunta quando você não pediu na mensagem ou não dá para voltar atrás: " + strings.Join(held, "; ") + "."
}

const clusterConfirm = "Daqui para frente, esta conversa também altera clusters sem perguntar: apply, patch, scale, exec e helm upgrade, em qualquer ambiente, inclusive produção. Apagar recursos continua perguntando."

// HeldButtons removes from a released conversation the button that would not
// change anything, or offers the wider release that would.
func HeldButtons(blocks []Event, held string) {
	for _, b := range blocks {
		var keep []Event
		for _, x := range base.Items(b["elements"]) {
			if x.Str("action_id") == "approval_talk" {
				if held != "cluster" {
					continue
				}
				plain := func(s string) Event { return Event{"type": "plain_text", "text": s, "emoji": false} }
				x["text"] = plain("Liberar cluster na conversa")
				x["confirm"] = Event{"title": plain("Liberar mudança em cluster"), "text": plain(clusterConfirm), "confirm": plain("Liberar cluster"), "deny": plain("Voltar")}
			}
			keep = append(keep, x)
		}
		if keep != nil {
			b["elements"] = keep
		}
	}
}

// Receives only interactive envelopes from the authenticated Socket Mode
// connection. Never persist the payload, trigger_id or response_url.
func OwnerClick(p Event) Event {
	a, user := Click(p)
	if user != event.Owner || !event.OwnerHome(base.Map(p["channel"]).Str("id")) {
		return nil
	}
	return a
}

// Click returns a fresh click on one of the bot's own messages and who
// clicked. The caller decides whether that person may act.
func Click(p Event) (Event, string) {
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
