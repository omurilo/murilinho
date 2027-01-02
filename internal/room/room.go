// Package room is the conversation of the panel: the same bot, without Slack.
// It keeps the messages in the database of the profile and answers the calls of
// Slack that the rest of the program already makes, so the queue, the approvals
// and the history do not know the difference.
//
// Only the owner writes here, and only after the login of this package.
package room

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/slack"
	"murilinho/internal/store"
)

// Event is a message or a block of it.
type Event = base.Object

// TextLimit is the longest message a person may write, in characters.
const TextLimit = 12000

// Room keeps the conversation of one profile.
type Room struct {
	db, reads *sql.DB
	mu        sync.Mutex
	status    map[string]string // what the bot is doing, by thread
	door      sync.Mutex
	fails     []time.Time
}

// New opens the conversation. What only reads uses the second connection, so a
// page left open never holds the write lock of the queue.
func New(db, reads *sql.DB) *Room {
	return &Room{db: db, reads: reads, status: map[string]string{}}
}

// Refused is an answer for the person, not a failure of the program.
type Refused string

func (e Refused) Error() string { return string(e) }

// API answers the calls of Slack about this conversation.
func (r *Room) API(ctx context.Context, _, method string, p map[string]any) (Event, error) {
	in := Event(p)
	switch method {
	case "chat.postMessage":
		ts, err := r.post(in)
		if err != nil {
			return nil, err
		}
		r.setStatus(in.Str("thread_ts"), "")
		return Event{"ok": true, "ts": ts, "channel": event.Room}, nil
	case "chat.postEphemeral":
		// Only the owner reads here, so there is nobody to hide it from.
		_, err := r.post(in)
		return Event{"ok": err == nil}, err
	case "chat.update":
		return r.one("UPDATE room_messages SET text=?,blocks=?,updated=? WHERE ts=?", in.Str("text"), blocks(in), store.Now(), in.Str("ts"))
	case "chat.delete":
		return r.one("DELETE FROM room_messages WHERE ts=?", in.Str("ts"))
	case "conversations.replies", "conversations.history":
		return r.read(in, method == "conversations.replies")
	case "assistant.threads.setStatus":
		r.setStatus(in.Str("thread_ts"), in.Str("status"))
		return Event{"ok": true}, nil
	case "reactions.add", "reactions.remove":
		return Event{"ok": true}, nil
	}
	return Event{"ok": false, "error": "not_in_panel"}, &slack.Problem{Code: "not_in_panel"}
}

func (r *Room) one(query string, args ...any) (Event, error) {
	res, err := r.db.Exec(query, args...)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return Event{"ok": false, "error": "message_not_found"}, &slack.Problem{Code: "message_not_found"}
	}
	return Event{"ok": true}, nil
}

func blocks(in Event) string {
	if in["blocks"] == nil {
		return "[]"
	}
	return base.JSON(in["blocks"])
}

// post keeps a message of the bot. The same client id never posts twice, so a
// delivery repeated after a crash is harmless.
func (r *Room) post(in Event) (ts string, err error) {
	err = store.Tx(r.db, func(tx *sql.Tx) error {
		client := in.Str("client_msg_id")
		if client != "" && tx.QueryRow("SELECT ts FROM room_messages WHERE client=?", client).Scan(&ts) == nil {
			return nil
		}
		ts, err = add(tx, in.Str("thread_ts"), event.BotUser, in.Str("text"), blocks(in), store.Int(in["file"]), client)
		return err
	})
	return ts, err
}

// add gives each message a time of its own, which is also its identity.
func add(tx *sql.Tx, thread, author, text, blocks string, file int64, client string) (string, error) {
	at := time.Now()
	for range 1000 {
		ts := slack.Stamp(at)
		in := thread
		if in == "" {
			in = ts
		}
		var taken bool
		if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM room_messages WHERE ts=?)", ts).Scan(&taken); err != nil {
			return "", err
		}
		if taken {
			at = at.Add(time.Microsecond)
			continue
		}
		now := store.Now()
		_, err := tx.Exec("INSERT INTO room_messages(ts,thread,author,text,blocks,file,client,created,updated) VALUES(?,?,?,?,?,?,nullif(?,''),?,?)", ts, in, author, text, blocks, file, client, now, now)
		return ts, err
	}
	return "", errors.New("conversa: sem horário livre")
}

// read follows the rules of Slack for the interval: the oldest message of the
// thread always comes, and what is asked with latest may be inclusive.
func (r *Room) read(in Event, replies bool) (Event, error) {
	where, args := "1=1", []any{}
	if replies {
		where, args = "thread=?", append(args, in.Str("ts"))
	}
	if v := in.Str("oldest"); v != "" {
		where, args = where+" AND ts>=?", append(args, v)
	}
	if v := in.Str("latest"); v != "" {
		where, args = where+" AND ts<=?", append(args, v)
	}
	rows, err := r.rows("SELECT * FROM (SELECT ts,thread,author,text,blocks FROM room_messages WHERE "+where+" ORDER BY ts DESC LIMIT 200) ORDER BY ts", args...)
	if err != nil {
		return nil, err
	}
	out := []any{}
	for _, m := range rows {
		one := Event{"type": "message", "ts": m["ts"], "user": m["author"], "text": m["text"], "thread_ts": m["thread"]}
		if m.Str("author") == event.BotUser {
			one["bot_id"] = "BPAINEL01"
		}
		if list := base.Items(Parse(m.Str("blocks"))); len(list) > 0 && m.Str("text") == "" {
			one["blocks"] = list
		}
		out = append(out, one)
	}
	return Event{"ok": true, "messages": out}, nil
}

func (r *Room) rows(query string, args ...any) (out []Event, err error) {
	tx, err := r.reads.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	return store.Rows(tx, query, args...)
}

func (r *Room) setStatus(thread, text string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if text == "" {
		delete(r.status, thread)
		return
	}
	r.status[thread] = text
}

// Say keeps what the owner wrote and hands it to the queue in the same
// transaction: a message on the screen is always a message received.
func (r *Room) Say(thread, text string, queue func(tx *sql.Tx, e Event) error) (string, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return "", Refused("Escreva o pedido.")
	}
	if utf8.RuneCountInString(text) > TextLimit {
		return "", Refused(fmt.Sprintf("O texto passa de %d caracteres. Divida em partes.", TextLimit))
	}
	var ts string
	err := store.Tx(r.db, func(tx *sql.Tx) error {
		if thread != "" {
			var known bool
			if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM room_messages WHERE thread=?)", thread).Scan(&known); err != nil {
				return err
			}
			if !known {
				return Refused("Conversa não encontrada. Comece outra.")
			}
		}
		var err error
		if ts, err = add(tx, thread, event.Owner, text, "[]", 0, ""); err != nil {
			return err
		}
		e := Event{"kind": "request", "user": event.Owner, "channel": event.Room, "ts": ts, "text": text}
		if thread != "" {
			e["thread_ts"] = thread
		}
		return queue(tx, e)
	})
	return ts, err
}

// Click turns a button of a message into the payload Slack would send. Only a
// button that is really on that message counts.
func (r *Room) Click(ts, action, value string) (Event, error) {
	rows, err := r.rows("SELECT ts,thread,text,blocks FROM room_messages WHERE ts=? AND author=?", ts, event.BotUser)
	if err != nil {
		return nil, err
	}
	if len(rows) != 1 {
		return nil, Refused("Esta mensagem não está mais na conversa.")
	}
	m := rows[0]
	for _, b := range base.Items(Parse(m.Str("blocks"))) {
		for _, x := range base.Items(b["elements"]) {
			if x.Str("type") != "button" || x.Str("action_id") != action || x.Str("value") != value {
				continue
			}
			now := slack.Stamp(time.Now())
			return Event{"type": "block_actions", "api_app_id": event.AppID, "team": Event{"id": event.Team}, "user": Event{"id": event.Owner}, "channel": Event{"id": event.Room},
				"container": Event{"type": "message", "message_ts": ts, "channel_id": event.Room, "thread_ts": m["thread"]},
				"message":   Event{"ts": ts, "thread_ts": m["thread"], "user": event.BotUser, "text": m["text"]},
				"actions":   []Event{{"type": "button", "action_id": action, "block_id": b.Str("block_id"), "value": value, "action_ts": now}}}, nil
		}
	}
	return nil, Refused("Este botão não vale mais. A conversa já andou.")
}

// Threads lists the conversations, the latest first.
func (r *Room) Threads() ([]Event, error) {
	rows, err := r.rows(`SELECT m.thread,max(m.ts) last,count(*) n,
 (SELECT text FROM room_messages x WHERE x.thread=m.thread AND x.author=?1 ORDER BY ts LIMIT 1) title,
 (SELECT text FROM room_messages x WHERE x.thread=m.thread ORDER BY ts DESC LIMIT 1) latest,
 EXISTS(SELECT 1 FROM room_messages x WHERE x.thread=m.thread AND x.blocks LIKE '%"type":"button"%' AND x.blocks LIKE '%"approval_%') waiting,
 EXISTS(SELECT 1 FROM jobs j WHERE j.conversation=?2||':'||m.thread AND j.status IN ('running','pending','retry_wait')) busy
 FROM room_messages m GROUP BY m.thread ORDER BY last DESC LIMIT 60`, event.Owner, event.Room)
	if err != nil {
		return nil, err
	}
	for _, t := range rows {
		title := strings.Join(strings.Fields(t.Str("title")), " ")
		if title == "" {
			title = "Avisos do bot"
		}
		t["title"], t["latest"] = base.Clip(title, 120), base.Clip(strings.Join(strings.Fields(t.Str("latest")), " "), 160)
		t["at"] = slack.Time(t["last"])
		t["waiting"], t["busy"] = store.Flag(t["waiting"]), store.Flag(t["busy"])
	}
	return rows, nil
}

// Messages reads one conversation and what the bot is doing in it.
func (r *Room) Messages(thread string) (Event, error) {
	rows, err := r.rows("SELECT * FROM (SELECT ts,author,text,blocks,file FROM room_messages WHERE thread=? ORDER BY ts DESC LIMIT 300) ORDER BY ts", thread)
	if err != nil {
		return nil, err
	}
	out := []Event{}
	for _, m := range rows {
		one := Event{"ts": m["ts"], "at": slack.Time(m["ts"]), "mine": m.Str("author") == event.Owner, "text": m["text"], "blocks": Parse(m.Str("blocks"))}
		if store.Int(m["file"]) > 0 {
			one["file"] = m["file"]
		}
		out = append(out, one)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return Event{"thread": thread, "messages": out, "status": r.status[thread]}, nil
}

// Parse reads the blocks as they were stored.
func Parse(raw string) any { return base.Parse(`{"v":` + raw + `}`)["v"] }

// File is where a published file is and its name.
func (r *Room) File(id int64) (path, name string, err error) {
	err = r.reads.QueryRow("SELECT f.path,f.name FROM job_files f JOIN room_messages m ON m.file=f.id WHERE f.id=?", id).Scan(&path, &name)
	if err == sql.ErrNoRows {
		err = Refused("Arquivo não encontrado nesta conversa.")
	}
	return
}
