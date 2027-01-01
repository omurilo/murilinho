package app

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"murilinho/internal/slack"
	"murilinho/internal/store"
)

func checkLogin(ctx context.Context, client *http.Client, address string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return false
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16384))
	return err == nil && strings.Contains(string(body), `action="/_login"`) && strings.Contains(string(body), `name="password"`)
}

func (g *remoteGate) monitorLogin(ctx context.Context) {
	client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for ctx.Err() == nil {
		delay := time.Second
		host := g.getHost()
		if host != "" {
			ok := checkLogin(ctx, client, "https://"+host+"/")
			g.mu.Lock()
			if ok {
				g.confirmedUntil = time.Now().Add(45 * time.Second)
				delay = 30 * time.Second
			} else {
				g.confirmedUntil = time.Time{}
				delay = 8 * time.Second
			}
			g.mu.Unlock()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

func tunnelRequest(e Event) (string, bool) {
	if !slackOwnerRequest(e) || !ownerHome(e.Str("channel")) || e.Has("files") || e.Has("attachments") || e.Has("subtype") || e.Has("edited") || e.Has("_review_resume") {
		return "", false
	}
	key, m := matchCommand(strings.ToLower(strings.TrimSpace(e.Str("text"))))
	if key != "tunnel" {
		return "", false
	}
	return m[1], true
}

// Credentials only flow between the local socket and the verified owner's
// ephemeral post. Never pass them to the durable outbox, logs or the model.
func ephemeralAccess(ctx context.Context, s slack.Client, call func(context.Context, string, map[string]any) (Event, error), rpc func(string, Event) (Event, error)) bool {
	bot, err := call(ctx, "auth.test", nil)
	if err != nil || bot.Str("user_id") != botUser || slackTeam == "" || bot.Str("team_id") != slackTeam {
		return false
	}
	dm, err := call(ctx, "conversations.open", Event{"users": owner})
	if err != nil || obj(dm["channel"]).Str("id") != botDM {
		return false
	}
	data, err := rpc(s.Root, Event{"action": "access"})
	if err != nil || data["ready"] != true || !data.Has("password") || tunnelHost.FindString(data.Str("url")) != data.Str("url") || data.Str("url") == "" {
		return false
	}
	checked, err := rpc(s.Root, Event{"action": "verify", "candidate": data["password"]})
	if err != nil || checked["verified"] != true {
		return false
	}
	msg := "Painel do Murilinho · acesso desta execução\n" + data.Str("url") + "\nCopie a próxima mensagem inteira. Ela contém só a senha temporária. Fechar o túnel encerra este acesso."
	post := func(body string, markup bool) bool {
		reply, err := call(ctx, "chat.postEphemeral", Event{"channel": botDM, "user": owner, "text": body, "mrkdwn": markup, "unfurl_links": false, "unfurl_media": false})
		return err == nil && reply["ok"] == true
	}
	return post(msg, true) && post(data.Str("password"), false)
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
		return "O processo iniciou, mas a página de login ainda não foi confirmada. Use túnel abrir para verificar de novo."
	}
	if op == "status" {
		return "Túnel ligado. Use túnel abrir para receber o acesso privado."
	}
	s := slack.Client{Root: root}
	if ephemeralAccess(ctx, s, s.Call, remoteRPC) {
		return "Túnel ligado. O Slack aceitou o acesso em duas mensagens efêmeras na sua DM."
	}
	return "Túnel ligado. Entrega privada não confirmada. Use ./murilinho remote access no Terminal."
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
		age := float64(time.Now().Unix()) - slack.Time(e.Str("ts"))
		if op, auth := tunnelRequest(e); auth && age >= -30 && age <= 300 {
			body = fn(ctx, r.Root, op)
		}
	}
	_, err = r.DB.ExecContext(ctx, "UPDATE jobs SET status='ready',response=?,updated=? WHERE id=? AND status='local_tunnel'", body, store.Now(), id)
	return err
}
