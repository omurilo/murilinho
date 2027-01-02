package app

import (
	"database/sql"
	"regexp"
	"strings"

	"murilinho/internal/event"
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

func workAudience(others string) string {
	switch others {
	case "":
		return "Não consegui conferir quem está no canal. Veja app status no terminal."
	case "0":
		return "Só você e o bot estão nele."
	}
	return "Outras pessoas no canal: " + others + ". Elas veem as respostas e as ações enviadas para aprovação."
}
