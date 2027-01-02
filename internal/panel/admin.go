package panel

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"murilinho/internal/access"
	"murilinho/internal/activity"
	"murilinho/internal/approval"
	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/reminder"
	"murilinho/internal/remote"
	"murilinho/internal/rules"
	"murilinho/internal/slack"
	"murilinho/internal/store"
	"murilinho/internal/works"
)

// Slack calls the API. Tests replace it.
//
// The panel edits what the chat commands already edit, with the same rules.
// Any program of this Mac can reach the panel, the engine included. So what
// gives someone power, or speaks for the owner, needs the panel password.
// Taking away, cancelling and postponing do not.
var Slack = func(root string) slack.Request { return slack.Client{Root: root}.Do }

func panelPassword(h Program, root string, p Event) error {
	pass := p.Str("approval_password")
	delete(p, "approval_password")
	if pass == "" || utf8.RuneCountInString(pass) > 200 {
		return approval.Refused("Confirme a senha do painel.")
	}
	if h.Room != nil && h.Room.Ready() && h.Room.Check(pass) == nil {
		return nil
	}
	result, err := Verify(root, Event{"action": "verify", "candidate": pass})
	if err != nil || result["verified"] != true {
		return approval.Refused("Senha não confirmada. Verifique o acesso remoto ou use a DM do bot.")
	}
	return nil
}

// Verify asks the tunnel about the password. Tests replace it.
var Verify = remote.Ask

// Directory remembers names for an hour. Without Slack the ID is shown.
type Directory struct {
	mu    sync.Mutex
	names map[string]string
	at    map[string]time.Time
	list  []Event
	full  time.Time
}

// People is the directory in use. Tests replace it.
var People = NewDirectory()

// NewDirectory starts empty.
func NewDirectory() *Directory {
	return &Directory{names: map[string]string{}, at: map[string]time.Time{}}
}

func (p *Directory) name(ctx context.Context, root, id string) string {
	p.mu.Lock()
	name, at := p.names[id], p.at[id]
	p.mu.Unlock()
	if time.Since(at) < time.Hour {
		return name
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	keep := time.Hour
	r, err := Slack(root)(ctx, "bot_token", "users.info", Event{"user": id})
	if got := slack.PersonName(base.Map(r["user"])); err == nil && got != "" {
		name = got
	} else {
		keep = time.Minute
		if name == "" {
			name = id
		}
	}
	p.mu.Lock()
	p.names[id], p.at[id] = name, time.Now().Add(keep-time.Hour)
	p.mu.Unlock()
	return name
}

func (p *Directory) search(ctx context.Context, root, text string) ([]Event, error) {
	words := strings.Fields(slack.Plain(strings.ToLower(text)))
	if len(words) == 0 || utf8.RuneCountInString(text) < 2 || utf8.RuneCountInString(text) > 60 {
		return []Event{}, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if time.Since(p.full) > time.Hour {
		ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
		defer cancel()
		list, params := []Event{}, Event{"limit": 1000}
		for range 20 {
			r, err := Slack(root)(ctx, "bot_token", "users.list", params)
			if err != nil {
				return nil, approval.Refused("Não consegui consultar as pessoas no Slack agora.")
			}
			for _, u := range base.Items(r["members"]) {
				if u.Has("deleted") || u.Has("is_bot") || u.Str("id") == event.Owner || u.Str("id") == event.BotUser || !event.SlackID.MatchString(u.Str("id")) {
					continue
				}
				list = append(list, Event{"id": u.Str("id"), "name": slack.PersonName(u), "title": base.Map(u["profile"]).Str("title"), "find": slack.Plain(strings.ToLower(u.Str("name") + " " + slack.PersonName(u) + " " + base.Map(u["profile"]).Str("display_name")))})
			}
			next := slack.Next(r)
			if next == "" || next == params.Str("cursor") {
				break
			}
			params["cursor"] = next
		}
		p.list, p.full = list, time.Now()
	}
	out := []Event{}
	for _, u := range p.list {
		ok := true
		for _, w := range words {
			ok = ok && strings.Contains(u.Str("find"), w)
		}
		if ok {
			out = append(out, Event{"id": u["id"], "name": u["name"], "title": activity.Text(u.Str("title"), 80)})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Str("name") < out[j].Str("name") })
	return out[:min(len(out), 12)], nil
}

func panelAdmin(ctx context.Context, h Program, db *sql.DB, root string) (Event, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	now := store.Now()
	grants, err := store.Rows(tx, "SELECT user,capability,expires_at,created FROM access_grants WHERE expires_at=0 OR expires_at>? ORDER BY created DESC", now)
	if err != nil {
		return nil, err
	}
	audit, err := store.Rows(tx, "SELECT at,action,user,capability,expires_at,source FROM access_audit WHERE action IN ('grant','revoke') ORDER BY id DESC LIMIT 20")
	if err != nil {
		return nil, err
	}
	uses, err := store.Rows(tx, "SELECT user,count(*) n,max(at) last FROM access_audit WHERE action='use' AND at>? GROUP BY user", now-30*86400)
	if err != nil {
		return nil, err
	}
	reminders, err := store.Rows(tx, "SELECT id,job_id,event,note,due,status,created FROM reminders WHERE status='pending' OR due>? ORDER BY status='pending' DESC,CASE WHEN status='pending' THEN due ELSE -due END LIMIT 60", now-7*86400)
	if err != nil {
		return nil, err
	}
	for _, r := range reminders {
		e := base.Parse(r.Str("event"))
		delete(r, "event")
		r["text"], r["note"], r["permalink"] = activity.Text(e.Str("text"), 500), activity.Text(r.Str("note"), reminder.NoteLimit), slackLink(e.Str("channel"), event.Thread(e))
	}
	watches, err := store.Rows(tx, `SELECT job id,'pr' kind,url target,state,expires,next>0 AND expires>?1 active,thread FROM agent_watches WHERE expires>?2
 UNION ALL SELECT job,CASE WHEN root='' THEN 'dm' ELSE 'thread' END,channel||':'||root,'',expires,due>0 AND expires>?1,destination FROM agent_thread_watch WHERE expires>?2 ORDER BY 6 DESC,1 DESC LIMIT 60`, now, now-7*86400)
	if err != nil {
		return nil, err
	}
	for _, w := range watches {
		if w.Str("kind") != "pr" {
			ch, root, _ := strings.Cut(w.Str("target"), ":")
			w["target"] = slackLink(ch, root)
		}
		w["permalink"] = slackLink(event.BotDM, w.Str("thread"))
		delete(w, "thread")
		w["active"] = store.Float(w["active"]) != 0
	}
	tx.Rollback()
	used := map[string]Event{}
	for _, u := range uses {
		used[u.Str("user")] = u
	}
	for _, list := range [][]Event{grants, audit} {
		for _, a := range list {
			a["name"] = People.name(ctx, root, a.Str("user"))
		}
	}
	for _, a := range grants {
		if u := used[a.Str("user")]; u != nil {
			a["uses"], a["last_use"] = u["n"], u["last"]
		}
		a["note"] = access.Note(a.Str("capability"))
	}
	caps := []Event{}
	for _, c := range access.Order {
		caps = append(caps, Event{"name": c, "note": access.Note(c)})
	}
	specs, problems := works.Catalog(root)
	list := []Event{}
	for _, s := range specs {
		var phases []string
		for _, p := range s.Phases {
			phases = append(phases, p.Title)
		}
		list = append(list, Event{"name": s.Name, "when": s.When, "reads": s.Reads, "delegated": s.Delegated, "phases": phases})
	}
	remote, _ := Verify(root, Event{"action": "status"})
	return Event{"now": now, "access": grants, "audit": audit, "capabilities": caps, "reminders": reminders, "watches": watches, "specialists": list, "specialist_problems": problems, "password_ready": remote["approval_verification"] == true || h.Room != nil && h.Room.Ready()}, nil
}

// slackLink opens a message of Slack, or the conversation of this page.
func slackLink(channel, ts string) string {
	if channel == event.Room {
		return "#talk-" + ts
	}
	if !event.SlackID.MatchString(channel) {
		return ""
	}
	out := "https://slack.com/archives/" + channel
	if slack.MessageTS.MatchString(ts) {
		out += "/p" + strings.ReplaceAll(ts, ".", "")
	}
	return out
}

// panelPost writes in the bot DM, so what is created here has a thread there.
func panelPost(ctx context.Context, root, text string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	r, err := Slack(root)(ctx, "bot_token", "chat.postMessage", Event{"channel": event.BotDM, "text": text, "unfurl_links": false})
	if ts := r.Str("ts"); err == nil && slack.MessageTS.MatchString(ts) {
		return ts, nil
	}
	return "", approval.Refused("Não consegui abrir a conversa no Slack. Nada foi criado.")
}

func panelChange(ctx context.Context, h Program, db *sql.DB, root string, p Event) (Event, error) {
	message := ""
	var err error
	switch p.Str("section") + " " + p.Str("action") {
	case "access grant":
		message, err = grantAccess(h, db, root, p)
	case "access revoke":
		user, capability := strings.ToUpper(p.Str("user")), p.Str("capability")
		if _, ok := access.Capabilities[capability]; !ok || !event.SlackID.MatchString(user) {
			return nil, approval.Refused("Acesso inválido.")
		}
		err = store.Tx(db, func(tx *sql.Tx) error {
			_, err := access.Command(tx, []string{"", "tirar", strings.ToLower(user), capability, "", ""}, "panel")
			return err
		})
		message = "Acesso retirado. Vale já para as próximas ações, inclusive de pedidos em andamento."
	case "reminder create":
		message, err = createReminder(ctx, h, db, root, p)
	case "reminder update":
		message, err = updateReminder(h, db, root, p)
	case "reminder cancel":
		message, err = reminder.Drop(db, fmt.Sprint(store.Int(p["id"])))
	case "watch create":
		message, err = createWatch(ctx, h, db, root, p)
	case "watch renew", "watch stop":
		message, err = changeWatch(db, p)
	default:
		return nil, approval.Refused("Ação inválida.")
	}
	if err != nil {
		var known approval.Refused
		if !errors.As(err, &known) && strings.HasSuffix(err.Error(), ".") {
			// The rules shared with the chat explain themselves in full sentences.
			err = approval.Refused(err.Error())
		}
		return nil, err
	}
	out, err := panelAdmin(ctx, h, db, root)
	if err == nil {
		out["message"] = message
	}
	return out, err
}

func grantAccess(h Program, db *sql.DB, root string, p Event) (string, error) {
	user, capability, term := strings.ToUpper(p.Str("user")), p.Str("capability"), p.Str("term")
	if !event.SlackID.MatchString(user) || !strings.ContainsAny(user[:1], "UW") || user == event.Owner || user == event.BotUser {
		return "", approval.Refused("Escolha uma pessoa da lista.")
	}
	if _, ok := access.Capabilities[capability]; !ok {
		return "", approval.Refused("Escolha um acesso da lista.")
	}
	m := []string{"", "dar", strings.ToLower(user), capability, "", ""}
	if term != "" {
		got := access.Cmd.FindStringSubmatch("acesso dar <@" + strings.ToLower(user) + "> " + capability + " " + term)
		if got == nil {
			return "", approval.Refused("Use um prazo como 2h ou 7d.")
		}
		m = got
	}
	if err := panelPassword(h, root, p); err != nil {
		return "", err
	}
	return "Acesso concedido.", store.Tx(db, func(tx *sql.Tx) error {
		reply, err := access.Command(tx, m, "panel")
		if err == nil && !strings.Contains(reply, "agora tem") {
			return approval.Refused(reply)
		}
		return err
	})
}

func panelWhen(p Event) (time.Time, error) {
	at, err := reminder.Time(strings.Replace(p.Str("when"), "T", " ", 1), time.Now())
	if err != nil {
		return at, approval.Refused(err.Error())
	}
	return at, nil
}

func reminderWords(text string, limit int) (string, error) {
	text = strings.TrimSpace(text)
	switch {
	case text == "":
		return "", approval.Refused("Escreva o que fazer na hora.")
	case utf8.RuneCountInString(text) > limit:
		return "", approval.Refused(fmt.Sprintf("O texto passa de %d caracteres. Resuma.", limit))
	case base.Sensitive.MatchString(text) || rules.CredentialShape.MatchString(text):
		return "", approval.Refused("O texto parece conter uma credencial. Nada foi gravado.")
	}
	return text, nil
}

// createReminder writes a request in the name of the owner for a later time.
func createReminder(ctx context.Context, h Program, db *sql.DB, root string, p Event) (string, error) {
	text, err := reminderWords(p.Str("text"), 2000)
	if err != nil {
		return "", err
	}
	at, err := panelWhen(p)
	if err != nil {
		return "", err
	}
	if err = panelPassword(h, root, p); err != nil {
		return "", err
	}
	var waiting int
	if err = db.QueryRow("SELECT count(*) FROM reminders WHERE status='pending'").Scan(&waiting); err != nil {
		return "", err
	}
	if waiting >= reminder.Pending {
		return "", approval.Refused("Já há muitos lembretes na fila. Cancele algum antes.")
	}
	ts, err := panelPost(ctx, root, "⏰ Lembrete criado no painel para "+at.Format("02/01 15:04")+"\n> "+strings.ReplaceAll(text, "\n", "\n> "))
	if err != nil {
		return "", err
	}
	e := Event{"kind": "request", "user": event.Owner, "channel": event.BotDM, "ts": ts, "thread_ts": ts, "text": text}
	e["_reminder"] = Event{"source": 0, "note": "Criado pelo proprietário no painel.", "chain": 0}
	return "Lembrete criado para " + at.Format("02/01 15:04") + ".", store.Tx(db, func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO reminders(job_id,event,motor,note,due,status,created) VALUES(0,?,?,?,?,'pending',?)", base.JSON(e), store.Conf(tx, "motor", "codex"), "Criado pelo proprietário no painel.", at.Unix(), store.Now())
		return err
	})
}

func updateReminder(h Program, db *sql.DB, root string, p Event) (string, error) {
	id := store.Int(p["id"])
	at, err := panelWhen(p)
	if err != nil {
		return "", err
	}
	var note string
	if err = db.QueryRow("SELECT note FROM reminders WHERE id=? AND status='pending'", id).Scan(&note); err != nil {
		return "", approval.Refused("Este lembrete já disparou ou foi cancelado.")
	}
	if p.Has("note") && strings.TrimSpace(p.Str("note")) != strings.TrimSpace(note) {
		if note, err = reminderWords(p.Str("note"), reminder.NoteLimit); err != nil {
			return "", err
		}
		// The engine reads the note when the time comes.
		if err = panelPassword(h, root, p); err != nil {
			return "", err
		}
	}
	return "Lembrete atualizado para " + at.Format("02/01 15:04") + ".", store.Tx(db, func(tx *sql.Tx) error {
		res, err := tx.Exec("UPDATE reminders SET due=?,note=?,event=json_set(event,'$._reminder.note',?) WHERE id=? AND status='pending'", at.Unix(), note, note, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return approval.Refused("Este lembrete já disparou ou foi cancelado.")
		}
		return nil
	})
}

func createWatch(ctx context.Context, h Program, db *sql.DB, root string, p Event) (string, error) {
	link := strings.TrimSpace(p.Str("link"))
	pull := h.PullWatch(link)
	ch, thread := "", ""
	if pull == "" {
		ch, thread = h.TalkWatch(link, p["whole_dm"] == true)
		if ch == "" {
			return "", approval.Refused("Cole o link de uma PR do GitHub ou de uma mensagem do Slack.")
		}
	}
	ts, err := panelPost(ctx, root, "👀 Acompanhamento criado no painel, por 24 h\n"+link)
	if err != nil {
		return "", err
	}
	out := "Acompanhamento criado por 24 h. Os avisos chegam na DM."
	if event.PanelOnly() {
		out = "Acompanhamento criado por 24 h. Os avisos chegam em Conversas."
	}
	return out, store.Tx(db, func(tx *sql.Tx) error {
		now := store.Now()
		e := Event{"channel": event.BotDM, "kind": "system_notice", "ts": ts, "thread_ts": ts}
		res, err := tx.Exec("INSERT INTO jobs(event_key,event,status,response,created,updated,conversation,kind) VALUES(?,?,'done','Acompanhamento criado no painel',?,?,?,'system_notice')", "notice:panel-watch:"+ts, base.JSON(e), now, now, "system:panel-watch:"+ts)
		if err != nil {
			return err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		if pull != "" {
			_, err = tx.Exec("INSERT INTO agent_watches(job,url,thread,next,expires) VALUES(?,?,?,?,?)", id, pull, ts, now, now+86400)
			return err
		}
		reply, err := h.Follow(tx, id, e, ch, thread)
		if err == nil && !strings.HasPrefix(reply, "Acompanhamento #") {
			return approval.Refused("Essa conversa já tem um acompanhamento ativo.")
		}
		return err
	})
}

func changeWatch(db *sql.DB, p Event) (string, error) {
	id, now := store.Int(p["id"]), store.Now()
	message, next, expires := "Acompanhamento encerrado.", 0.0, now
	if p.Str("action") == "renew" {
		message, next, expires = "Acompanhamento renovado por mais 24 h.", now, now+86400
	}
	return message, store.Tx(db, func(tx *sql.Tx) error {
		changed := int64(0)
		for _, q := range []string{"UPDATE agent_watches SET next=?,expires=?,revision=revision+1 WHERE job=?", "UPDATE agent_thread_watch SET due=?,expires=?,revision=revision+1 WHERE job=?"} {
			res, err := tx.Exec(q, next, expires, id)
			if err != nil {
				return err
			}
			n, _ := res.RowsAffected()
			changed += n
		}
		if changed != 1 {
			return approval.Refused("Acompanhamento não encontrado.")
		}
		return nil
	})
}
