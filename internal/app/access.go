package app

import (
	"database/sql"
	"fmt"
	"strings"

	"murilinho/internal/access"
	"murilinho/internal/approval"
	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/store"
)

// A delegated local command runs exactly as the owner's, and is audited.
func delegatedCommand(tx *sql.Tx, id int64, e Event) (string, error) {
	if !access.Guest(e) || e.Has("files") || e.Has("attachments") || e.Has("subtype") || e.Has("edited") {
		return "", nil
	}
	text := strings.ToLower(strings.TrimSpace(event.Mention.ReplaceAllString(e.Str("text"), "")))
	key, _ := matchCommand(text)
	for capability, cmd := range access.Capabilities {
		if cmd == "" || cmd != key || !access.Holds(tx, e.Str("user"), capability) {
			continue
		}
		if err := access.Audit(tx, "use", e.Str("user"), capability, 0, event.Key(e)); err != nil {
			return "", err
		}
		as := Event{"kind": "request", "user": event.Owner, "channel": e.Str("channel"), "thread_ts": event.Thread(e), "ts": e.Str("ts"), "text": text}
		return command(tx, id, as)
	}
	return "", nil
}

// Tells the owner that a person without access asked for something to be done.
func ownerAsk(tx *sql.Tx, j Job, e Event) error {
	place, thread := event.ApprovalPlace(Event{})
	now := store.Now()
	body := fmt.Sprintf("<@%s> me pediu algo que só você pode liberar · Pedido #%d", e.Str("user"), j.ID)
	if v := approval.Line(e.Str("text"), 300); v != "" {
		body += "\nPedido: " + v
	}
	if link := e.Str("permalink"); strings.HasPrefix(link, "https://") && !strings.ContainsAny(link, " <>|") {
		body += "\n" + link
	}
	who := e.Str("user")
	switch {
	case access.Builds(tx, e):
		body += "\nIsso ficou fora do acesso implementar dessa pessoa."
	case access.Delegated(tx, e):
		body += fmt.Sprintf("\nO acesso dessa pessoa é só de leitura. Para liberar mudança de código e PR, envie acesso dar <@%s> implementar 1d e peça para ela repetir.", who)
	default:
		body += fmt.Sprintf("\nRespondi sem ferramentas. Para liberar por um tempo, envie acesso dar <@%s> leitura 1h para consultas, ou acesso dar <@%s> implementar 1d para mudança de código e PR, e peça para a pessoa repetir.", who, who)
	}
	body += " Para fazer você mesmo, me peça nesta conversa."
	key := fmt.Sprintf("access:%d", j.ID)
	_, err := tx.Exec("INSERT OR IGNORE INTO jobs(event_key,event,status,response,created,updated,conversation,kind) VALUES(?,?,'ready',?,?,?,?,'system_notice')", "notice:"+key, base.JSON(Event{"channel": place, "thread_ts": thread, "kind": "system_notice", "ts": fmt.Sprint(now), "text": ""}), body, now, now, "system:"+key)
	return err
}
