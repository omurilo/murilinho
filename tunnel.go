package main

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"time"
)

func tunnelRequest(e Event) (string, bool) {
	if !slackOwnerRequest(e) || e.str("channel") != botDM || e.has("files") || e.has("attachments") || e.has("subtype") || e.has("edited") || e.has("_review_resume") {
		return "", false
	}
	key, m := matchCommand(strings.ToLower(strings.TrimSpace(e.str("text"))))
	if key != "tunnel" {
		return "", false
	}
	return m[1], true
}

// Credentials only flow between the local socket and the verified owner's
// ephemeral post. Never pass them to the durable outbox, logs or the model.
func ephemeralAccess(ctx context.Context, s Slack, call func(context.Context, string, map[string]any) (Event, error), rpc func(string, Event) (Event, error)) bool {
	bot, err := call(ctx, "auth.test", nil)
	if err != nil || bot.str("user_id") != botUser || slackTeam == "" || bot.str("team_id") != slackTeam {
		return false
	}
	dm, err := call(ctx, "conversations.open", Event{"users": owner})
	if err != nil || obj(dm["channel"]).str("id") != botDM {
		return false
	}
	data, err := rpc(s.Root, Event{"action": "access"})
	if err != nil || data["ready"] != true || !data.has("password") || tunnelHost.FindString(data.str("url")) != data.str("url") || data.str("url") == "" {
		return false
	}
	msg := "Painel do Murilinho · acesso desta execução\n" + data.str("url") + "\nSenha temporária `" + data.str("password") + "`\nAo fechar o túnel, esse acesso expira."
	reply, err := call(ctx, "chat.postEphemeral", Event{"channel": botDM, "user": owner, "text": msg, "unfurl_links": false, "unfurl_media": false})
	return err == nil && reply["ok"] == true
}

func controlTunnel(ctx context.Context, root, op string) string {
	if op == "fechar" {
		if remoteCommand(ctx, root, "stop") != nil {
			return "Não consegui confirmar o fechamento. Confira no Terminal."
		}
		return "Túnel fechado. O painel local continua disponível."
	}
	if op == "abrir" {
		if remoteCommand(ctx, root, "start-quiet") != nil {
			return "Não consegui confirmar a abertura. Consulte túnel status."
		}
	}
	r, err := remoteRPC(root, Event{"action": "status"})
	if err != nil {
		if os.IsNotExist(err) {
			return "Túnel desligado. Use túnel abrir na DM."
		}
		return "Não consegui verificar o túnel."
	}
	if r["ready"] != true {
		return "Túnel iniciando. Use túnel abrir novamente para receber o acesso."
	}
	if op == "status" {
		return "Túnel ligado. Use túnel abrir para receber o acesso privado."
	}
	s := Slack{Root: root}
	if ephemeralAccess(ctx, s, s.Call, remoteRPC) {
		return "Túnel ligado. O Slack aceitou o acesso em mensagem efêmera na sua DM."
	}
	return "Túnel ligado. Entrega privada não confirmada. Use ./murilinho remoto acesso no Terminal."
}

func (r Runtime) handleTunnel(ctx context.Context, fn func(context.Context, string, string) string) error {
	var id int64
	var raw string
	err := r.DB.QueryRow("SELECT id,event FROM jobs WHERE status='local_tunnel' ORDER BY id LIMIT 1").Scan(&id, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	body := "Comando antigo ou inválido. Envie um novo comando de túnel na DM do bot."
	if e, ok := parseEvent([]byte(raw)); ok {
		age := float64(time.Now().Unix()) - slackTime(e.str("ts"))
		if op, auth := tunnelRequest(e); auth && age >= -30 && age <= 300 {
			body = fn(ctx, r.Root, op)
		}
	}
	_, err = r.DB.ExecContext(ctx, "UPDATE jobs SET status='ready',response=?,updated=? WHERE id=? AND status='local_tunnel'", body, unixNow(), id)
	return err
}
