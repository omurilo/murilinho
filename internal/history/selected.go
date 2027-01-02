package history

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/slack"
)

// Selected reads the message, the document or the conversation that the owner
// pointed to, outside the thread of the request.
func Selected(ctx context.Context, api slack.Request, e Event) ([]Event, error) {
	if !event.FromOwner(e) || e.Str("channel") != event.BotDM {
		return nil, nil
	}
	ref := base.Map(e["_selected"])
	if !ref.Has("channel") {
		text := strings.ToLower(e.Str("text"))
		if !AboutScreen.MatchString(text) {
			return nil, nil
		}
		ref = base.Map(e["_screen"])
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
			file := base.Map(page["file"])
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
	r := Reader{API: api}
	method := "conversations.history"
	params := Event{"channel": ch, "limit": 6, "latest": e.Str("ts"), "inclusive": true}
	if thread := ref.Str("thread_ts"); slack.FullTS.MatchString(thread) {
		method = "conversations.replies"
		params["ts"] = thread
	}
	// Read the selected message even when it falls outside the first page.
	if ts := ref.Str("message_ts"); slack.FullTS.MatchString(ts) {
		params["oldest"] = ts
		params["latest"] = ts
	}
	page, err := r.Read(ctx, source, method, params)
	if err != nil {
		return nil, err
	}
	rows := base.Items(page["messages"])
	if ts := ref.Str("message_ts"); ts != "" {
		var found bool
		for _, m := range rows {
			if m.Str("ts") == ts {
				found = true
				Attach(e, m)
			}
		}
		if !found {
			return nil, fmt.Errorf("mensagem selecionada indisponível")
		}
		if ts == ref.Str("thread_ts") {
			delete(params, "oldest")
			params["latest"] = e.Str("ts")
			if replies, err := r.Read(ctx, source, method, params); err == nil {
				rows = Merge(rows, base.Items(replies["messages"]))
			}
		}
	}
	return []Event{{"origem_externa": ch, "mensagens": Bound(rows)}}, nil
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

// AboutScreen finds a text about what is open on the screen.
var AboutScreen = regexp.MustCompile(`(?i)\b(isso aqui|essa aqui|(?:essa|esta|nessa|nesta|dessa|desta|a) (?:thread|mensagem|conversa|dm|lista)|(?:esse|este|nesse|neste|desse|deste) (?:canal|canvas|suporte|documento)|(?:canvas|documento|suporte|canal) aberto|(?:lista|conversa|dm|thread) aberta|contexto atual|como respondo|o que respondo|(?:analisa|investiga|resume|olha|confere|explique|explica) (?:aqui|isso))\b`)
