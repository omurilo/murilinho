package message

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"murilinho/internal/approval"
	"murilinho/internal/attachment"
	"murilinho/internal/base"
	"murilinho/internal/engine"
	"murilinho/internal/event"
	"murilinho/internal/gate"
	"murilinho/internal/reminder"
	"murilinho/internal/review"
	"murilinho/internal/rules"
	"murilinho/internal/slack"
	"murilinho/internal/store"
	"murilinho/internal/works"
)

// Pause measures time spent on the owner, so it does not count as engine time.
type Pause struct {
	mu    sync.Mutex
	total time.Duration
	since time.Time
}

// While counts the time of fn.
func (h *Pause) While(fn func() bool) bool {
	h.mu.Lock()
	h.since = time.Now()
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		h.total += time.Since(h.since)
		h.since = time.Time{}
		h.mu.Unlock()
	}()
	return fn()
}

// Sum is the time so far.
func (h *Pause) Sum() time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.since.IsZero() {
		return h.total
	}
	return h.total + time.Since(h.since)
}

// Messenger attends what one run asked.
type Messenger struct {
	DB       *sql.DB
	API      slack.Request
	Job, Run int64
	Origin   Event
	Root     string // profile folder, where the request's outbox lives
	Consult  bool   // a consultation always asks before sending
	Approve  func(Event) bool
	Stop     func() // ends the run when an approval expires, so it can be renewed
	Works    *works.Desk
	OnlyWork bool // another person's request: no message and no reminder
}

// Serve handles one request at a time until the engine stops.
func (m Messenger) Serve(ctx context.Context) {
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			m.next(ctx)
		}
	}
}

func (m Messenger) next(ctx context.Context) {
	var id int64
	var raw string
	if m.DB.QueryRowContext(ctx, "SELECT id,request FROM outgoing_messages WHERE run_id=? AND status='pending' ORDER BY id LIMIT 1", m.Run).Scan(&id, &raw) != nil {
		return
	}
	// Claimed before acting: a message is never attempted twice.
	res, err := m.DB.Exec("UPDATE outgoing_messages SET status='working',updated=? WHERE id=? AND status='pending'", store.Now(), id)
	if err != nil {
		return
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return
	}
	state := "done"
	text, err := m.Handle(ctx, id, base.Parse(raw))
	if err != nil {
		state, text = "failed", err.Error()
	}
	_, _ = m.DB.Exec("UPDATE outgoing_messages SET status=?,result=?,updated=? WHERE id=?", state, text, store.Now(), id)
}

// Handle attends one request and returns the answer for the engine.
func (m Messenger) Handle(ctx context.Context, id int64, request Event) (string, error) {
	in := base.Map(request["input"])
	if works.IsTool(request.Str("tool")) {
		if m.Works == nil {
			return "", errors.New("Este pedido não usa trabalhos. Siga sem eles.")
		}
		return m.Works.Handle(ctx, request.Str("tool"), in)
	}
	if m.OnlyWork {
		return "", errors.New("Ferramenta indisponível para este pedido.")
	}
	if event.PanelOnly() && base.In(request.Str("tool"), Find, Send, Edit, Delete) {
		return "", errors.New("Este perfil não está conectado ao Slack. Nada foi enviado.")
	}
	switch request.Str("tool") {
	case Find:
		return m.Find(ctx, in.Str("nome"))
	case reminder.Set:
		return reminder.Add(m.DB, m.Job, m.Origin, !m.Consult, in, time.Now())
	case reminder.List:
		return reminder.Rows(m.DB)
	case reminder.Cancel:
		return reminder.Drop(m.DB, in.Str("numero"))
	case Send, Edit:
	case Delete:
		return m.remove(ctx, in.Str("canal"), in.Str("ts"))
	default:
		return "", errors.New("Ferramenta desconhecida.")
	}
	edit := request.Str("tool") == Edit
	target, ts := in.Str("destino"), in.Str("thread_ts")
	if edit {
		target, ts = in.Str("canal"), in.Str("ts")
	}
	text, as, file := strings.TrimSpace(in.Str("texto")), in.Str("como"), in.Str("arquivo")
	if as == "" {
		as = "bot"
	}
	switch {
	case !approval.Target.MatchString(target) || edit && strings.ContainsAny(target[:1], "UW"):
		return "", errors.New("Destino inválido. Use o ID do Slack. A ferramenta " + Find + " encontra pelo nome.")
	case ts != "" && !slack.MessageTS.MatchString(ts) || edit && ts == "":
		return "", errors.New("Timestamp inválido.")
	case as != "bot" && as != "dono":
		return "", errors.New("Identidade inválida. Use bot ou dono.")
	case text == "":
		return "", errors.New("Mensagem vazia.")
	case utf8.RuneCountInString(text) > Limit:
		return "", fmt.Errorf("A mensagem passa de %d caracteres e não caberia inteira na aprovação. Encurte ou divida.", Limit)
	case rules.CredentialShape.MatchString(text):
		return "", errors.New("O texto parece conter uma credencial. Nada foi enviado.")
	case !edit && as == "bot" && target == m.Origin.Str("channel") && ts == event.Thread(m.Origin):
		return "", errors.New("Esta é a thread do pedido. Use a resposta final, que o controlador publica.")
	}
	identity := map[string]string{"bot": "bot_token", "dono": "token_send"}[as]
	person, where, err := m.describe(ctx, identity, target)
	if err != nil {
		return "", err
	}
	proposal := Event{"target": target, "person": person, "where": where, "as": as, "thread": ts, "edit": edit, "text": text}
	var attached attachment.File
	if file != "" {
		// The owner's credential only writes text, see Slack.request.
		if edit || as != "bot" {
			return "", errors.New("Arquivo só vai em mensagem nova e como bot. Nada foi enviado.")
		}
		if attached, _, err = m.pick(file); err != nil {
			return "", err
		}
		proposal["file"], proposal["size"], proposal["digest"] = attached.Name, attached.Size, attached.Digest
	}
	if !m.Allowed(proposal) {
		if m.Stop != nil && review.Lapsed(m.DB, m.Run) {
			m.Stop()
			return "", errors.New(review.LapsedReply)
		}
		return "", errors.New("O proprietário não aprovou. Nada foi enviado. Não repita o envio. Pergunte o que mudar.")
	}
	// Once approved, finish even if the engine stops meanwhile.
	send, cancel := context.WithTimeout(context.WithoutCancel(ctx), 45*time.Second)
	defer cancel()
	if file == "" {
		return m.post(send, id, identity, proposal)
	}
	// What leaves is what was approved.
	now, data, err := m.pick(file)
	if err != nil || now.Digest != attached.Digest {
		return "", errors.New("O arquivo mudou depois da aprovação. Nada foi enviado.")
	}
	slot, err := m.API(send, "bot_token", "files.getUploadURLExternal", Event{"filename": attached.Name, "length": attached.Size})
	if err == nil && slot.Str("file_id") == "" {
		err = errors.New("slack:request")
	}
	if err == nil {
		if e := slack.PutFile(send, slot.Str("upload_url"), data); e != nil {
			return "", errors.New("Não consegui subir o arquivo: " + e.Error() + ". Nada foi enviado.")
		}
	}
	if err != nil {
		var known *slack.Problem
		if errors.As(err, &known) {
			return "", Problem(err)
		}
		return "", errors.New("Não consegui preparar o arquivo. Nada foi enviado.")
	}
	out, channel, err := m.deliver(send, id, identity, proposal)
	if err != nil {
		return "", err
	}
	params := Event{"files": []Event{{"id": slot.Str("file_id"), "title": attached.Name}}, "channel_id": channel}
	if ts != "" {
		params["thread_ts"] = ts
	}
	if _, err = m.API(send, "bot_token", "files.completeUploadExternal", params); err != nil {
		var known *slack.Problem
		if !errors.As(err, &known) {
			return "", errors.New(out + " O Slack não confirmou o arquivo " + attached.Name + ". Ele pode ter saído. Não repita o envio. Peça para o proprietário conferir.")
		}
		return "", errors.New(out + " Mas o arquivo " + attached.Name + " não foi: " + strings.TrimSuffix(strings.TrimSuffix(Problem(err).Error(), " Nada foi enviado."), ".") + ". Não repita a mensagem.")
	}
	return out + " Arquivo " + attached.Name + " anexado.", nil
}

// pick reads a file of this request's outbox, under the same checks as
// the files published with the answer.
func (m Messenger) pick(name string) (attachment.File, []byte, error) {
	_, out := attachment.Folders(m.Root, m.Job)
	dir, err := filepath.EvalSymlinks(out)
	filesRoot, rootErr := filepath.EvalSymlinks(engine.Dir(m.Root))
	switch {
	case m.Root == "" || name != filepath.Base(name) || strings.HasPrefix(name, "."):
		return attachment.File{}, nil, errors.New("Informe só o nome de um arquivo da pasta de saída deste pedido. Nada foi enviado.")
	case err != nil || rootErr != nil || dir != filepath.Join(filesRoot, "files", fmt.Sprint(m.Job), "saida"):
		return attachment.File{}, nil, errors.New("Não achei a pasta de saída deste pedido. Nada foi enviado.")
	}
	path := filepath.Join(out, name)
	if _, err = os.Lstat(path); err != nil {
		return attachment.File{}, nil, errors.New("Arquivo " + attachment.Name(name) + " não está na pasta de saída deste pedido. Grave-o lá antes. Nada foi enviado.")
	}
	data, err := attachment.Read(path)
	if err != nil {
		return attachment.File{}, nil, errors.New("Arquivo " + attachment.Name(name) + " recusado: " + err.Error() + ". Nada foi enviado.")
	}
	return attachment.File{Path: path, Name: attachment.Name(name), Digest: fmt.Sprintf("%x", sha256.Sum256(data)), Size: int64(len(data))}, data, nil
}

// remove deletes a message of the bot. The owner's credential cannot delete,
// see Slack.request, so there is no identity to choose.
func (m Messenger) remove(ctx context.Context, channel, ts string) (string, error) {
	switch {
	case !approval.Target.MatchString(channel) || strings.ContainsAny(channel[:1], "UW"):
		return "", errors.New("Canal inválido. Use o ID do canal ou da conversa.")
	case !slack.MessageTS.MatchString(ts):
		return "", errors.New("Timestamp inválido.")
	}
	person, where, err := m.describe(ctx, "bot_token", channel)
	if err != nil {
		return "", errors.New(deleteWords.Replace(err.Error()))
	}
	// The owner reads what will disappear. Without it there is nothing to approve.
	text := ""
	r, err := m.API(ctx, "bot_token", "conversations.replies", Event{"channel": channel, "ts": ts, "latest": ts, "oldest": ts, "inclusive": true, "limit": 1})
	for _, item := range base.Items(r["messages"]) {
		if err == nil && item.Str("ts") == ts {
			if text = strings.TrimSpace(item.Str("text")); text == "" {
				text = "(mensagem sem texto)"
			}
		}
	}
	if text == "" {
		return "", errors.New("Não consegui ler essa mensagem para mostrar ao proprietário. Confira o canal e o timestamp. Nada foi apagado.")
	}
	if cut := []rune(text); len(cut) > Limit {
		text = string(cut[:Limit]) + "…"
	}
	if !m.Allowed(Event{"target": channel, "person": person, "where": where, "as": "bot", "thread": ts, "delete": true, "text": text}) {
		if m.Stop != nil && review.Lapsed(m.DB, m.Run) {
			m.Stop()
			return "", errors.New(review.LapsedReply)
		}
		return "", errors.New("O proprietário não aprovou. Nada foi apagado. Não repita. Pergunte o que mudar.")
	}
	send, cancel := context.WithTimeout(context.WithoutCancel(ctx), 45*time.Second)
	defer cancel()
	if r, err = m.API(send, "bot_token", "chat.delete", Event{"channel": channel, "ts": ts}); err == nil && r["ok"] != true {
		err = errors.New("unconfirmed")
	}
	if err != nil {
		return "", errors.New(deleteWords.Replace(Problem(err).Error()))
	}
	return fmt.Sprintf("Mensagem apagada. Canal %s, ts %s.", channel, ts), nil
}

var deleteWords = strings.NewReplacer("Nada foi enviado", "Nada foi apagado", "A mensagem pode ter saído. Não repita o envio", "A mensagem pode ter sido apagada. Não repita", "preparar o envio", "apagar")

// A run-wide grant covers sending text as the bot. Speaking as the owner,
// deleting and attaching a file always ask, except in admin mode.
func (m Messenger) Allowed(p Event) bool {
	if gate.Mode(m.DB) == engine.ModeAdmin && !m.Consult {
		return true
	}
	if p.Str("as") == "bot" && !p.Has("delete") && !p.Has("file") && approval.RunCovers(m.DB, m.Run, approval.MessageMethod, Event{}) {
		return true
	}
	return m.Approve != nil && m.Approve(p)
}

// Problem explains a refusal of Slack, and whether the message may have left.
func Problem(err error) error {
	var p *slack.Problem
	if err != nil && base.In(err.Error(), "slack:credential_unavailable", "slack:invalid_parameter", "slack:invalid_scope", "slack:request") {
		return errors.New("Não consegui preparar o envio. Confira as credenciais do perfil. Nada foi enviado.")
	}
	if !errors.As(err, &p) || base.In(p.Code, "api_error", "internal_error", "fatal_error", "request_timeout", "service_unavailable") {
		return errors.New("O Slack não confirmou. A mensagem pode ter saído. Não repita o envio. Peça para o proprietário conferir.")
	}
	hint := map[string]string{
		"not_in_channel":         "o bot não está no canal. Peça para convidarem o bot",
		"channel_not_found":      "canal não encontrado ou sem acesso",
		"user_not_found":         "pessoa não encontrada",
		"missing_scope":          "falta permissão no app do Slack. Rode ./murilinho app status e app update no terminal",
		"cant_update_message":    "só dá para editar mensagem da mesma identidade",
		"cant_delete_message":    "só dá para apagar mensagem do próprio bot",
		"edit_window_closed":     "o prazo de edição do Slack venceu",
		"message_not_found":      "mensagem não encontrada",
		"thread_not_found":       "thread não encontrada",
		"is_archived":            "canal arquivado",
		"cannot_dm_bot":          "não dá para mandar DM para um bot",
		"restricted_action":      "o canal restringe quem pode publicar",
		"ratelimited":            "limite do Slack. Aguarde um minuto",
		"msg_too_long":           "mensagem longa demais",
		"not_allowed_token_type": "tipo de credencial recusado pelo Slack",
	}[p.Code]
	if hint == "" {
		hint = p.Code
	}
	return errors.New("O Slack recusou: " + hint + ". Nada foi enviado.")
}

// describe names the destination for the approval. A direct conversation must
// be tied to a person; other names are optional, because the ID is always shown.
func (m Messenger) describe(ctx context.Context, identity, target string) (person, where string, err error) {
	if identity == "token_send" {
		identity = "token"
	}
	person = target
	if target[0] == 'D' {
		person = ""
	}
	if strings.ContainsAny(target[:1], "CGD") {
		person = ""
		r, e := m.API(ctx, identity, "conversations.info", Event{"channel": target})
		c := base.Map(r["channel"])
		if target[0] == 'D' {
			if e != nil || !approval.Target.MatchString(c.Str("user")) {
				return "", "", errors.New("Não consegui conferir de quem é essa conversa. Use o ID da pessoa. Nada foi enviado.")
			}
			person = c.Str("user")
		} else {
			if e == nil && c.Str("name") != "" {
				where = "#" + c.Str("name")
			}
			return "", where, nil
		}
	}
	for _, who := range []string{"bot_token", "token"} {
		r, e := m.API(ctx, who, "users.info", Event{"user": person})
		if u := base.Map(r["user"]); e == nil && u != nil {
			where = slack.PersonName(u)
			break
		}
	}
	return person, where, nil
}

func (m Messenger) post(ctx context.Context, id int64, identity string, p Event) (string, error) {
	out, _, err := m.deliver(ctx, id, identity, p)
	return out, err
}

// deliver also tells which conversation received the message.
func (m Messenger) deliver(ctx context.Context, id int64, identity string, p Event) (string, string, error) {
	channel := p.Str("target")
	if strings.ContainsAny(channel[:1], "UW") {
		r, err := m.API(ctx, identity, "conversations.open", Event{"users": channel})
		if err != nil {
			var known *slack.Problem
			if errors.As(err, &known) {
				return "", "", Problem(err)
			}
			return "", "", errors.New("Não consegui abrir a conversa. Nada foi enviado.")
		}
		if channel = base.Map(r["channel"]).Str("id"); channel == "" {
			return "", "", errors.New("Não consegui abrir a conversa. Nada foi enviado.")
		}
	}
	params := Event{"channel": channel, "text": p.Str("text"), "blocks": []Event{{"type": "markdown", "text": p.Str("text")}}}
	method, done := "chat.postMessage", "Mensagem enviada"
	if p.Has("edit") {
		method, done = "chat.update", "Mensagem editada"
		params["ts"] = p.Str("thread")
	} else {
		params["client_msg_id"] = slack.MessageID(fmt.Sprintf("outgoing:%d", id))
		params["unfurl_links"] = false
		if p.Str("thread") != "" {
			params["thread_ts"] = p.Str("thread")
		}
	}
	r, err := m.API(ctx, identity, method, params)
	if err != nil {
		return "", "", Problem(err)
	}
	ts := r.Str("ts")
	if r["ok"] != true || ts == "" {
		return "", "", Problem(errors.New("unconfirmed"))
	}
	out := fmt.Sprintf("%s. Canal %s, ts %s.", done, channel, ts)
	if l, err := m.API(ctx, "bot_token", "chat.getPermalink", Event{"channel": channel, "message_ts": ts}); err == nil && l.Str("permalink") != "" {
		out += " Link: " + l.Str("permalink")
	}
	return out, channel, nil
}

// Find looks for people and channels by name.
func (m Messenger) Find(ctx context.Context, name string) (string, error) {
	want := strings.ToLower(strings.TrimLeft(strings.TrimSpace(name), "@#"))
	if utf8.RuneCountInString(want) < 2 {
		return "", errors.New("Informe pelo menos duas letras do nome.")
	}
	words := strings.Fields(slack.Plain(want))
	match := func(values ...string) bool {
		all := slack.Plain(strings.Join(values, " "))
		for _, w := range words {
			if !strings.Contains(all, w) {
				return false
			}
		}
		return len(words) > 0
	}
	var out, failed []string
	complete := true
	scan := func(method, key string, params Event, line func(Event) string) {
		for page := 0; ; page++ {
			if page == 20 {
				complete = false
				return
			}
			r, err := m.API(ctx, "bot_token", method, params)
			if err != nil {
				failed = append(failed, map[string]string{"members": "pessoas", "channels": "canais"}[key])
				return
			}
			for _, item := range base.Items(r[key]) {
				if v := line(item); v != "" {
					if len(out) == 25 {
						complete = false
						return
					}
					out = append(out, v)
				}
			}
			next := slack.Next(r)
			if next == "" || next == params.Str("cursor") {
				return
			}
			params["cursor"] = next
		}
	}
	scan("users.list", "members", Event{"limit": 1000}, func(u Event) string {
		p := base.Map(u["profile"])
		if u.Has("deleted") || u.Has("is_bot") || !match(u.Str("name"), u.Str("real_name"), p.Str("real_name"), p.Str("display_name")) {
			return ""
		}
		return fmt.Sprintf("pessoa %s · %s · @%s · %s", u.Str("id"), slack.PersonName(u), p.Str("display_name"), p.Str("title"))
	})
	scan("conversations.list", "channels", Event{"limit": 1000, "exclude_archived": true, "types": "public_channel,private_channel"}, func(c Event) string {
		if !match(c.Str("name")) {
			return ""
		}
		return fmt.Sprintf("canal %s · #%s", c.Str("id"), c.Str("name"))
	})
	text := strings.Join(out, "\n")
	if text == "" {
		text = "Nenhum resultado."
	}
	if len(failed) > 0 {
		text += "\nNão consegui pesquisar " + strings.Join(failed, " e ") + ". Podem faltar permissões do app. Se houver outra ferramenta de busca no Slack, use-a, ou peça o ID ao proprietário."
	}
	if !complete {
		text += "\nLista incompleta. Pesquise um nome mais específico."
	}
	return text, nil
}
