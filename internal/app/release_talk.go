package app

import (
	"database/sql"
	"regexp"

	"murilinho/internal/approval"
	"murilinho/internal/engine"
	"murilinho/internal/event"
	"murilinho/internal/gate"
)

// A conversation release means what it says: from then on the conversation runs
// without asking, until the owner ends it. Only what is hard to take back or
// reaches production, credentials and messages still ask.
const (
	talkAsks = "Merge, deploy, pipeline e mudança em cluster ou nuvem rodam quando você pedir na mensagem; sem pedido, perguntam. Sempre perguntam: valor de credencial, apagar em cluster ou nuvem, push forçado, mensagens e as regras do próprio bot."
)

var talkCmd = regexp.MustCompile(`^(?:liberar|libera[cç][aã]o)(?: (conversa|cluster|status|encerrar))?$`)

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
		if err := gate.ReleaseTalk(tx, key); err != nil {
			return "", err
		}
		out := "Conversa liberada daqui para frente. " + talkAsks + " Para parar: liberar encerrar."
		if gate.Mode(tx) != engine.ModeRisk {
			out += " Isso só tem efeito no modo perigoso."
		}
		return out, approval.Audit(tx, id, 0, "talk_release", "slack")
	case "cluster":
		if gate.TalkUntil(tx, key) == 0 {
			return "Libere a conversa antes: liberar conversa.", nil
		}
		if err := gate.ReleaseCluster(tx, key); err != nil {
			return "", err
		}
		return "Mudança em cluster liberada nesta conversa, em qualquer ambiente. Apagar recursos continua perguntando. Para parar: liberar encerrar.", approval.Audit(tx, id, 0, "talk_cluster", "slack")
	case "encerrar":
		if err := gate.End(tx, key); err != nil {
			return "", err
		}
		return "Liberação encerrada. As próximas ações desta conversa voltam a pedir aprovação.", approval.Audit(tx, id, 0, "talk_end", "slack")
	}
	if gate.TalkUntil(tx, key) > 0 {
		if gate.ClusterReleased(tx, key) {
			return "Esta conversa está liberada, inclusive para mudança em cluster. Para parar: liberar encerrar.", nil
		}
		return "Esta conversa está liberada. " + talkAsks + " Para parar: liberar encerrar.", nil
	}
	return "Esta conversa não está liberada. Para liberar, envie liberar conversa na thread do pedido.", nil
}
