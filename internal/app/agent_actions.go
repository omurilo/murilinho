package app

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"maps"
	"regexp"
	"strconv"
	"strings"

	"murilinho/internal/approval"
	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/slack"
	"murilinho/internal/store"
)

func plain(s string) Event { return Event{"type": "plain_text", "text": s} }

var agentShortcuts = map[string]string{
	"agent_investigate": "Investigue a mensagem selecionada e apresente evidências.",
	"agent_card":        "Crie um card para a mensagem selecionada, verificando duplicatas antes.",
	"agent_draft":       "Prepare uma resposta à mensagem selecionada, sem enviar.",
	"agent_support":     "Analise o suporte selecionado e indique o próximo passo.",
	"agent_watch":       "Acompanhar respostas desta thread por 24 h",
}
var agentFollowups = map[string]string{
	"agent_evidence": "Mostre as evidências e as fontes da resposta",
	"agent_draft":    "Prepare uma comunicação, sem enviar, baseada na resposta",
	"agent_fix":      "Proponha uma correção, sem executar, para a resposta",
	"agent_card":     "Crie um card, verificando duplicatas antes, com base na resposta",
	"agent_peer":     "Faça uma revisão crítica somente de leitura da resposta",
}

func followupBlocks(id int64) []Event {
	v := strconv.FormatInt(id, 10)
	buttons := []Event{}
	for _, pair := range [][2]string{{"evidence", "Evidências"}, {"draft", "Rascunho"}, {"fix", "Propor correção"}, {"card", "Criar card"}, {"peer", "Outro motor"}, {"up", "👍"}, {"down", "👎"}} {
		b := agentButton(pair[0], pair[1], v)
		if pair[0] == "card" {
			b["confirm"] = Event{"title": plain("Criar card"), "text": plain("Solicitar a criação de um card desta resposta?"), "confirm": plain("Solicitar"), "deny": plain("Cancelar")}
		}
		buttons = append(buttons, b)
	}
	return []Event{{"type": "actions", "block_id": "agent:" + v, "elements": buttons}}
}

// Slack message_action can omit both api_app_id and action_ts. Only a
// Socket Mode hello for our app can supply the missing app identity.
// Never extend this fallback to buttons, approvals or other interactions.
func (w *slackWatcher) messageShortcut(ctx context.Context, p Event, socketApp string) bool {
	if p.Str("type") != "message_action" || event.AppID == "" || (socketApp != "" && socketApp != event.AppID) {
		return false
	}
	if _, present := p["api_app_id"]; !present && socketApp == event.AppID {
		p = maps.Clone(p)
		p["api_app_id"] = socketApp
	}
	return w.agentAction(ctx, p)
}

func (w *slackWatcher) agentAction(ctx context.Context, p Event) bool {
	if w.db == nil || event.BotDM == "" || event.Owner == "" || event.AppID == "" || event.Team == "" || obj(p["user"]).Str("id") != event.Owner || obj(p["team"]).Str("id") != event.Team || p.Str("api_app_id") != event.AppID {
		return false
	}
	var ts, text, thread, peerID, actionKey string
	var source Event
	switch p.Str("type") {
	case "message_action":
		text = agentShortcuts[p.Str("callback_id")]
		ts = p.Str("action_ts")
		if _, present := p["action_ts"]; !present {
			// A retry can arrive with a new envelope ID. Persist only a derived
			// identifier, never the temporary trigger or the response URL.
			trigger := p.Str("trigger_id")
			if trigger == "" {
				return false
			}
			actionKey = "shortcut:" + slack.MessageID(trigger)
		}
		m := obj(p["message"])
		ch := obj(p["channel"]).Str("id")
		if text == "" || !event.SlackID.MatchString(ch) || !menuStamp.MatchString(m.Str("ts")) || !menuStamp.MatchString(event.Thread(m)) {
			return false
		}
		source = Event{"channel": ch, "thread_ts": event.Thread(m), "message_ts": m.Str("ts")}
	case "block_actions":
		actions := base.Items(p["actions"])
		if len(actions) != 1 {
			return false
		}
		a := actions[0]
		ts = a.Str("action_ts")
		key := a.Str("action_id")
		if obj(p["view"]).Str("type") == "home" && obj(p["container"]).Str("type") == "view" {
			if strings.HasPrefix(key, "home_approval_") {
				w.homeDecision(ctx, a)
				return true
			}
			if a.Str("value") != "home" {
				return false
			}
			if key == "agent_refresh" {
				go w.publishHome(ctx)
				return true
			}
			text = map[string]string{"agent_pending": "pendências", "agent_settings": "ajuda", "agent_recent": "histórico recente"}[key]
		} else {
			if approval.OwnerClick(p) == nil || obj(p["channel"]).Str("id") != event.BotDM || a.Str("block_id") != "agent:"+a.Str("value") {
				return false
			}
			id, err := strconv.ParseInt(a.Str("value"), 10, 64)
			if err != nil || id < 1 {
				return false
			}
			var raw string
			if w.db.QueryRowContext(ctx, "SELECT event FROM jobs WHERE id=? AND status='done' AND kind='request'", id).Scan(&raw) != nil {
				return false
			}
			original := base.Parse(raw)
			if !event.FromOwner(original) || original.Str("channel") != event.BotDM || original.Str("delivery_ts") != obj(p["container"]).Str("message_ts") {
				return false
			}
			thread = event.Thread(original)
			if key == "agent_up" || key == "agent_down" {
				res, err := w.db.ExecContext(ctx, "INSERT INTO agent_feedback VALUES(?,?,?) ON CONFLICT(job) DO UPDATE SET rating=excluded.rating,stamp=excluded.stamp WHERE excluded.stamp>stamp", id, key, slack.Time(ts))
				if err == nil {
					if n, _ := res.RowsAffected(); n == 1 {
						hint := "Avaliação registrada. Para salvar uma preferência de estilo, envie preferência NOME = texto na DM."
						_ = store.Tx(w.db, func(tx *sql.Tx) error {
							if suggestion := feedbackHint(tx, id, key); suggestion != "" {
								hint = "Avaliação registrada. Para adotar esta sugestão, envie na DM\n" + suggestion
							}
							return nil
						})
						go func() {
							_, _ = w.api(ctx, "bot_token", "chat.postEphemeral", Event{"channel": event.BotDM, "user": event.Owner, "thread_ts": thread, "text": hint})
						}()
					}
				}
				return true
			}
			if key == "agent_peer" {
				peerID = a.Str("value")
			}
			if cmd := agentFollowups[key]; cmd != "" {
				text = fmt.Sprintf("%s do pedido #%d.", cmd, id)
			}
		}
	}
	if actionKey == "" {
		if !menuStamp.MatchString(ts) || store.Now()-slack.Time(ts) > 120 || slack.Time(ts) > store.Now()+30 {
			return false
		}
		actionKey = ts
	}
	if text == "" {
		return false
	}
	res, err := w.db.ExecContext(ctx, "INSERT OR IGNORE INTO agent_actions VALUES(?)", actionKey)
	if err != nil {
		return true
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return true
	}
	go func() {
		if thread == "" {
			msg, err := w.api(ctx, "bot_token", "chat.postMessage", Event{"channel": event.BotDM, "text": text, "client_msg_id": slack.MessageID("agent:" + actionKey)})
			if err != nil || !menuStamp.MatchString(msg.Str("ts")) {
				log.Print("Slack: não foi possível confirmar abertura da DM do agente")
				return
			}
			thread = msg.Str("ts")
			if ts == "" {
				ts = thread
			}
		}
		e := Event{"kind": "request", "user": event.Owner, "channel": event.BotDM, "ts": ts, "thread_ts": thread, "text": text, "_menu_click": true}
		if source != nil {
			e["_selected"] = source
		}
		if peerID != "" {
			e["_peer"] = peerID
		}
		if err := w.emit(e); err != nil {
			log.Print("Slack: falha ao registrar ação do agente")
		}
	}()
	return true
}

func selectedHistory(ctx context.Context, api slack.Request, e Event) ([]Event, error) {
	if !event.FromOwner(e) || e.Str("channel") != event.BotDM {
		return nil, nil
	}
	ref := obj(e["_selected"])
	if !ref.Has("channel") {
		text := strings.ToLower(e.Str("text"))
		if !contextRequest.MatchString(text) {
			return nil, nil
		}
		ref = obj(e["_screen"])
		if doc := ref.Str("document"); event.SlackID.MatchString(doc) {
			if ref.Str("document_kind") == "list" {
				page, err := api(ctx, "bot_token", "slackLists.items.list", Event{"list_id": doc, "limit": 20, "include_list": true})
				if err != nil {
					return nil, err
				}
				var items []Event
				for _, row := range base.Items(page["items"]) {
					items = append(items, base.Pick(row, "id", "fields", "updated_timestamp"))
				}
				return []Event{{"lista_externa": doc, "itens": safeList(items), "mais": slack.Next(page) != ""}}, nil
			}
			page, err := api(ctx, "bot_token", "files.info", Event{"file": doc})
			if err != nil {
				return nil, err
			}
			file := obj(page["file"])
			if file.Str("id") != doc {
				return nil, fmt.Errorf("canvas indisponível")
			}
			e["files"] = append(base.Items(e["files"]), Event{"id": doc, "file_access": "check_file_info"})
			return []Event{{"canvas_externo": doc, "nome": base.SafeText(file.Str("title"), 120)}}, nil
		}
		if ref.Str("channel") == event.BotDM {
			return nil, nil
		}
	}
	ch := ref.Str("channel")
	if !event.SlackID.MatchString(ch) {
		return nil, nil
	}
	source := Event{"kind": "request", "channel": ch, "user": event.Owner}
	r := slackReader{api: api}
	method := "conversations.history"
	params := Event{"channel": ch, "limit": 6, "latest": e.Str("ts"), "inclusive": true}
	if thread := ref.Str("thread_ts"); menuStamp.MatchString(thread) {
		method = "conversations.replies"
		params["ts"] = thread
	}
	// Read the selected message even when it falls outside the first page.
	if ts := ref.Str("message_ts"); menuStamp.MatchString(ts) {
		params["oldest"] = ts
		params["latest"] = ts
	}
	page, err := r.read(ctx, source, method, params)
	if err != nil {
		return nil, err
	}
	rows := base.Items(page["messages"])
	if ts := ref.Str("message_ts"); ts != "" {
		var found bool
		for _, m := range rows {
			if m.Str("ts") == ts {
				found = true
				slackAttach(e, m)
			}
		}
		if !found {
			return nil, fmt.Errorf("mensagem selecionada indisponível")
		}
		if ts == ref.Str("thread_ts") {
			delete(params, "oldest")
			params["latest"] = e.Str("ts")
			if replies, err := r.read(ctx, source, method, params); err == nil {
				rows = slackMerge(rows, base.Items(replies["messages"]))
			}
		}
	}
	return []Event{{"origem_externa": ch, "mensagens": slackBound(rows)}}, nil
}

func safeList(items []Event) []Event {
	out := []Event{}
	remaining := 16000
	for _, item := range items {
		raw := base.JSON(item)
		if len(raw) > remaining {
			break
		}
		remaining -= len(raw)
		out = append(out, item)
	}
	return out
}

var contextRequest = regexp.MustCompile(`(?i)\b(isso aqui|essa aqui|(?:essa|esta|nessa|nesta|dessa|desta|a) (?:thread|mensagem|conversa|dm|lista)|(?:esse|este|nesse|neste|desse|deste) (?:canal|canvas|suporte|documento)|(?:canvas|documento|suporte|canal) aberto|(?:lista|conversa|dm|thread) aberta|contexto atual|como respondo|o que respondo|(?:analisa|investiga|resume|olha|confere|explique|explica) (?:aqui|isso))\b`)
