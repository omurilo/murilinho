package app

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"
	"time"

	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/slack"
	"murilinho/internal/store"
)

// The work channel behaves like the bot DM for its owner. Authority always
// comes from the owner's Slack identity, never from being in the channel.
var workCmd = regexp.MustCompile(`^canal(?: de trabalho)? (aqui|status|desligar|<#([a-z0-9]+)(?:\|[^>]*)?>)$`)

func workCommand(tx *sql.Tx, e Event, m []string) (string, error) {
	current := store.Conf(tx, "work_channel", "")
	if m[1] == "status" {
		if current == "" {
			return "Sem canal de trabalho. No canal desejado, envie @bot canal aqui.", nil
		}
		state := map[string]string{"ok": "ouvindo", "": "aguardando a primeira leitura"}[store.Conf(tx, "work_channel_state", "")]
		if state == "" {
			state = "sem acesso. Convide o bot para o canal e confira as permissões do app"
		}
		return "Canal de trabalho: <#" + current + "> · " + state + ". " + workAudience(store.Conf(tx, "work_channel_others", "")), nil
	}
	if !event.FromOwner(e) || e.Has("files") || e.Has("attachments") || e.Has("subtype") || e.Has("edited") || e.Has("_review_resume") {
		return "Use uma mensagem nova, sem anexos.", nil
	}
	id := ""
	switch m[1] {
	case "desligar":
	case "aqui":
		id = e.Str("channel")
	default:
		id = strings.ToUpper(m[2])
	}
	if m[1] != "desligar" && !event.ChannelID.MatchString(id) {
		return "Escolha um canal. Envie @bot canal aqui dentro dele, ou canal #nome na DM.", nil
	}
	if _, err := tx.Exec("INSERT OR REPLACE INTO config VALUES('work_channel',?),('work_channel_state',''),('work_channel_others','')", id); err != nil {
		return "", err
	}
	if id == "" {
		return "Canal de trabalho desligado. Fora da DM, volto a exigir menção.", nil
	}
	return "Canal de trabalho: <#" + id + ">. Leio suas mensagens ali sem menção, e os comandos e aprovações também funcionam nele. Só você pode me dar ordens, mas quem estiver no canal vê as respostas e as ações enviadas para aprovação. Use canal desligar para sair.", nil
}

func (w *slackWatcher) work(ctx context.Context, deep bool) error {
	if w.db == nil {
		return nil
	}
	if err := event.RefreshWork(w.db); err != nil {
		return err
	}
	ch := event.WorkChannel()
	if ch == "" {
		delete(w.state, "work")
		return nil
	}
	st := base.Map(w.state["work"])
	if st == nil || st.Str("id") != ch || base.Map(st["threads"]) == nil {
		// Messages sent before the owner chose the channel are not requests.
		now := slack.Stamp(time.Now())
		st = Event{"id": ch, "last": now, "since": now, "threads": Event{}}
		w.state["work"] = st
	}
	last := st.Str("last")
	rows, err := w.messages(ctx, "bot_token", ch, "", last)
	if err == nil {
		for _, m := range rows {
			if err := w.emit(watchEvent(m, ch, "", "request")); err != nil {
				return err
			}
			st["last"] = m.Str("ts")
		}
		err = w.replies(ctx, ch, deep, st.Str("since"), base.Map(st["threads"]))
	}
	if err == nil && (deep || st["counted"] != true) {
		st["counted"] = true
		if err = w.audience(ctx, ch); err != nil {
			return err
		}
	}
	state := "ok"
	if err != nil {
		var problem *slack.Problem
		if !errors.As(err, &problem) || problem.Delay > 0 {
			return err
		}
		state = problem.Code
	}
	_, err = w.db.Exec("INSERT INTO config VALUES('work_channel_state',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value WHERE value!=excluded.value", state)
	return err
}

func workAudience(others string) string {
	switch others {
	case "":
		return "Não consegui conferir quem está no canal. Veja app status no terminal."
	case "0":
		return "Só você e o bot estão nele."
	}
	return "Outras pessoas no canal: " + others + ". Elas veem as respostas e as ações enviadas para aprovação."
}

// audience is informative. A missing scope leaves the count unknown.
func (w *slackWatcher) audience(ctx context.Context, ch string) error {
	others, p := 0, Event{"channel": ch, "limit": 200}
	for page := 0; page < 10; page++ {
		r, err := w.api(ctx, "bot_token", "conversations.members", p)
		if err != nil {
			return watchTransient(err)
		}
		for _, u := range base.Strings(r["members"]) {
			if u != event.Owner && u != event.BotUser {
				others++
			}
		}
		next := slack.Next(r)
		if next == "" || next == p.Str("cursor") {
			break
		}
		p["cursor"] = next
	}
	_, err := w.db.Exec("INSERT INTO config VALUES('work_channel_others',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value WHERE value!=excluded.value", others)
	return err
}
