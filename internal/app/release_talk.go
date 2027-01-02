package app

import (
	"database/sql"
	"regexp"
	"strings"

	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/rules"
	"murilinho/internal/store"
)

// A conversation release means what it says: from then on the conversation runs
// without asking, until the owner ends it. Only what is hard to take back or
// reaches production, credentials and messages still ask.
const (
	talkSource = "slack-talk"
	talkYears  = 100
	talkAsks   = "Merge, deploy, pipeline e mudança em cluster ou nuvem rodam quando você pedir na mensagem; sem pedido, perguntam. Sempre perguntam: valor de credencial, apagar em cluster ou nuvem, push forçado, mensagens e as regras do próprio bot."
)

var talkCmd = regexp.MustCompile(`^(?:liberar|libera[cç][aã]o)(?: (conversa|cluster|status|encerrar))?$`)

func talkUntil(q interface {
	QueryRow(string, ...any) *sql.Row
}, conversation string) float64 {
	var until float64
	if conversation == "" || q.QueryRow("SELECT until FROM conversation_grants WHERE conversation=? AND until>?", conversation, store.Now()).Scan(&until) != nil {
		return 0
	}
	return until
}

func releaseTalk(tx *sql.Tx, conversation string) error {
	_, err := tx.Exec("INSERT OR REPLACE INTO conversation_grants(conversation,created,until) VALUES(?,?,?)", conversation, store.Now(), store.Now()+talkYears*365*86400)
	return err
}

func talkCommand(tx *sql.Tx, id int64, e Event, v string) (string, error) {
	key := event.Conversation(e)
	if v == "conversa" || v == "cluster" || v == "encerrar" {
		if !event.FromOwner(e) || !event.OwnerHome(e.Str("channel")) || e.Has("files") || e.Has("attachments") || e.Has("subtype") || e.Has("edited") || e.Has("_review_resume") {
			return "Use uma mensagem nova na DM do bot ou no canal de trabalho, sem anexos.", nil
		}
		if e.Str("thread_ts") == "" {
			return "Envie dentro da thread do pedido. A liberação vale só para ela.", nil
		}
	}
	switch v {
	case "conversa":
		if err := releaseTalk(tx, key); err != nil {
			return "", err
		}
		out := "Conversa liberada daqui para frente. " + talkAsks + " Para parar: liberar encerrar."
		if canonicalMode(store.Conf(tx, "permission_mode", modeRisk)) != modeRisk {
			out += " Isso só tem efeito no modo perigoso."
		}
		return out, authAudit(tx, id, 0, "talk_release", "slack")
	case "cluster":
		if talkUntil(tx, key) == 0 {
			return "Libere a conversa antes: liberar conversa.", nil
		}
		if err := releaseCluster(tx, key); err != nil {
			return "", err
		}
		return "Mudança em cluster liberada nesta conversa, em qualquer ambiente. Apagar recursos continua perguntando. Para parar: liberar encerrar.", authAudit(tx, id, 0, "talk_cluster", "slack")
	case "encerrar":
		if _, err := tx.Exec("DELETE FROM config WHERE key=?", clusterKey(key)); err != nil {
			return "", err
		}
		if _, err := tx.Exec("DELETE FROM conversation_grants WHERE conversation=?", key); err != nil {
			return "", err
		}
		return "Liberação encerrada. As próximas ações desta conversa voltam a pedir aprovação.", authAudit(tx, id, 0, "talk_end", "slack")
	}
	if talkUntil(tx, key) > 0 {
		if clusterReleased(tx, key) {
			return "Esta conversa está liberada, inclusive para mudança em cluster. Para parar: liberar encerrar.", nil
		}
		return "Esta conversa está liberada. " + talkAsks + " Para parar: liberar encerrar.", nil
	}
	return "Esta conversa não está liberada. Para liberar, envie liberar conversa na thread do pedido.", nil
}

// talkApproved reports whether the conversation release covers this action.
// Unknown tools never are, and connectors only when their name is harmless.
func talkApproved(db *sql.DB, root, conversation, method string, p Event) bool {
	if talkUntil(db, conversation) == 0 {
		return false
	}
	held := rules.Held(root, method, p)
	return len(held) == 0 || rules.OnlyCluster(held) && clusterReleased(db, conversation)
}

func clusterKey(conversation string) string { return "talk_cluster:" + conversation }

func clusterReleased(q interface {
	QueryRow(string, ...any) *sql.Row
}, conversation string) bool {
	var at float64
	return talkUntil(q, conversation) > 0 && q.QueryRow("SELECT value FROM config WHERE key=?", clusterKey(conversation)).Scan(&at) == nil
}

func releaseCluster(tx *sql.Tx, conversation string) error {
	_, err := tx.Exec("INSERT OR REPLACE INTO config(key,value) VALUES(?,?)", clusterKey(conversation), store.Now())
	return err
}

// heldNote explains an approval in a conversation already released.
func heldNote(held []string) string {
	if len(held) == 0 {
		return "A conversa está liberada, mas a avaliação deste comando ficou em dúvida."
	}
	return "A conversa está liberada, mas isto pergunta quando você não pediu na mensagem ou não dá para voltar atrás: " + strings.Join(held, "; ") + "."
}

const clusterConfirm = "Daqui para frente, esta conversa também altera clusters sem perguntar: apply, patch, scale, exec e helm upgrade, em qualquer ambiente, inclusive produção. Apagar recursos continua perguntando."

// heldButtons removes from a released conversation the button that would not
// change anything, or offers the wider release that would.
func heldButtons(blocks []Event, held string) {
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
