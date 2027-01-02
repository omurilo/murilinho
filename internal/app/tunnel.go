package app

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"time"

	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/panel"
	"murilinho/internal/remote"
	"murilinho/internal/room"
	"murilinho/internal/slack"
	"murilinho/internal/store"
)

func tunnelRequest(e Event) (string, bool) {
	if !event.FromOwner(e) || !event.OwnerHome(e.Str("channel")) || e.Has("files") || e.Has("attachments") || e.Has("subtype") || e.Has("edited") || e.Has("_review_resume") {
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
	if err != nil || bot.Str("user_id") != event.BotUser || event.Team == "" || bot.Str("team_id") != event.Team {
		return false
	}
	dm, err := call(ctx, "conversations.open", Event{"users": event.Owner})
	if err != nil || obj(dm["channel"]).Str("id") != event.BotDM {
		return false
	}
	data, err := rpc(s.Root, Event{"action": "access"})
	if err != nil || data["ready"] != true || !data.Has("password") || !remote.Address(data.Str("url")) {
		return false
	}
	checked, err := rpc(s.Root, Event{"action": "verify", "candidate": data["password"]})
	if err != nil || checked["verified"] != true {
		return false
	}
	msg := "Painel do Murilinho · acesso desta execução\n" + data.Str("url") + "\nCopie a próxima mensagem inteira. Ela contém só a senha temporária. Fechar o túnel encerra este acesso."
	post := func(body string, markup bool) bool {
		reply, err := call(ctx, "chat.postEphemeral", Event{"channel": event.BotDM, "user": event.Owner, "text": body, "mrkdwn": markup, "unfurl_links": false, "unfurl_media": false})
		return err == nil && reply["ok"] == true
	}
	return post(msg, true) && post(data.Str("password"), false)
}

// remoteAccess says what the tunnel may open and which process it follows.
func remoteAccess(root string) remote.Access {
	return remote.Access{
		Root:       root,
		Name:       func() string { return event.BotName },
		Serves:     remoteRoute,
		Upload:     panel.UploadRoute,
		UploadSize: room.MaxUpload,
		UploadTime: panel.UploadTime,
		Controller: func() (int, error) { return livePID(root) },
	}
}

func remoteRoute(method, path string) bool {
	return base.In(path, "/", "/api/state", "/api/settings/parallelism", "/api/settings/updates") || method == "POST" && path == "/api/admin" || panel.Talks.MatchString(path) || panel.Jobs.MatchString(path) || method == "GET" && panel.Reads.MatchString(path)
}

func controlTunnel(ctx context.Context, root, op string) string {
	if op == "fechar" {
		if remoteAccess(root).Command(ctx, "stop") != nil {
			return "Não consegui confirmar o fechamento. Confira no Terminal."
		}
		return "Túnel fechado. O painel local continua disponível."
	}
	if op == "abrir" {
		if remoteAccess(root).Command(ctx, "start-quiet") != nil {
			return "Não consegui confirmar a abertura. Consulte túnel status."
		}
	}
	r, err := remote.Ask(root, Event{"action": "status"})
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
	if event.PanelOnly() {
		// The conversation of the panel is kept, and a password is not.
		return "Túnel ligado. Para ver o link e a senha, rode ./murilinho remote access no Terminal. A senha não aparece aqui porque esta conversa fica guardada."
	}
	s := slack.Client{Root: root}
	if ephemeralAccess(ctx, s, s.Call, remote.Ask) {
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
	if e, ok := event.Parse([]byte(raw)); ok {
		age := float64(time.Now().Unix()) - slack.Time(e.Str("ts"))
		if op, auth := tunnelRequest(e); auth && age >= -30 && age <= 300 {
			body = fn(ctx, r.Root, op)
		}
	}
	_, err = r.DB.ExecContext(ctx, "UPDATE jobs SET status='ready',response=?,updated=? WHERE id=? AND status='local_tunnel'", body, store.Now(), id)
	return err
}
