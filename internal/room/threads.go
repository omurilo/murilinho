package room

import (
	"database/sql"
	"fmt"
	"strings"
	"unicode/utf8"

	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/slack"
	"murilinho/internal/store"
)

const (
	threadsShown = 60
	titleLimit   = 120
)

// plain removes case and the accents of Portuguese, so the search finds both
// ways of writing.
var plain = strings.NewReplacer("á", "a", "à", "a", "â", "a", "ã", "a", "ä", "a", "é", "e", "ê", "e", "è", "e", "í", "i", "ó", "o", "ô", "o", "õ", "o", "ö", "o", "ú", "u", "ü", "u", "ç", "c")

func folded(s string) string { return plain.Replace(strings.ToLower(s)) }

// Threads lists the conversations: the pinned ones, then the latest. A search
// looks in every message and also finds what is archived. An archived
// conversation comes back with a new message, or while it waits for the owner.
func (r *Room) Threads(search string, archived bool) ([]Event, error) {
	search = folded(strings.TrimSpace(search))
	var found map[string]bool
	if search != "" {
		rows, err := r.rows(`SELECT thread,text FROM room_messages UNION ALL SELECT thread,title FROM room_threads
 UNION ALL SELECT m.thread,f.name FROM room_files f JOIN room_messages m ON m.ts=f.ts`)
		if err != nil {
			return nil, err
		}
		found = map[string]bool{}
		for _, m := range rows {
			if t := m.Str("thread"); !found[t] && strings.Contains(folded(m.Str("text")), search) {
				found[t] = true
			}
		}
	}
	rows, err := r.rows(`WITH t AS (SELECT m.thread,max(m.ts) last,count(*) n,
 EXISTS(SELECT 1 FROM room_messages x WHERE x.thread=m.thread AND x.blocks LIKE '%"type":"button"%' AND x.blocks LIKE '%"approval_%') waiting
 FROM room_messages m GROUP BY m.thread)
 SELECT t.*,coalesce(s.title,'') name,coalesce(s.pinned,0) pinned,coalesce(s.archived,'')>=t.last archived,
 coalesce((SELECT text FROM room_messages x WHERE x.thread=t.thread AND x.author=?1 AND x.text!='' ORDER BY ts LIMIT 1),
  (SELECT f.name FROM room_files f JOIN room_messages x ON x.ts=f.ts WHERE x.thread=t.thread ORDER BY f.rowid LIMIT 1),'') title,
 coalesce((SELECT text FROM room_messages x WHERE x.ts=t.last AND x.text!=''),(SELECT '📎 '||name FROM room_files WHERE ts=t.last ORDER BY rowid LIMIT 1),'') latest,
 (SELECT author FROM room_messages x WHERE x.ts=t.last)=?1 mine,
 EXISTS(SELECT 1 FROM jobs j WHERE j.conversation=?2||':'||t.thread AND j.status IN ('running','pending','retry_wait')) busy
 FROM t LEFT JOIN room_threads s ON s.thread=t.thread ORDER BY pinned DESC,last DESC`, event.Owner, event.Room)
	if err != nil {
		return nil, err
	}
	out := []Event{}
	for _, t := range rows {
		for _, k := range []string{"waiting", "busy", "pinned", "archived", "mine"} {
			t[k] = store.Flag(t[k])
		}
		hidden := t["archived"] == true && t["waiting"] != true
		if found != nil && !found[t.Str("thread")] || found == nil && hidden != archived {
			continue
		}
		if len(out) == threadsShown {
			break
		}
		title := strings.Join(strings.Fields(t.Str("name")), " ")
		if title == "" {
			title = strings.Join(strings.Fields(t.Str("title")), " ")
		}
		if title == "" {
			title = "Avisos do bot"
		}
		delete(t, "name")
		t["title"], t["latest"] = base.Clip(title, titleLimit), base.Clip(strings.Join(strings.Fields(t.Str("latest")), " "), 160)
		t["at"] = slack.Time(t["last"])
		out = append(out, t)
	}
	return out, nil
}

// Arrange changes how a conversation appears in the list. It changes nothing
// for the bot.
func (r *Room) Arrange(thread, what, title string) error {
	title = strings.Join(strings.Fields(title), " ")
	if utf8.RuneCountInString(title) > titleLimit {
		return Refused(fmt.Sprintf("Use um nome de até %d caracteres.", titleLimit))
	}
	return store.Tx(r.db, func(tx *sql.Tx) error {
		var last sql.NullString
		if err := tx.QueryRow("SELECT max(ts) FROM room_messages WHERE thread=?", thread).Scan(&last); err != nil {
			return err
		}
		if !last.Valid {
			return Refused("Conversa não encontrada.")
		}
		set, value := "", any(nil)
		switch what {
		case "rename": // an empty name goes back to the first message
			set, value = "title", title
		case "pin":
			set, value = "pinned", 1
		case "unpin":
			set, value = "pinned", 0
		case "archive":
			set, value = "archived", last.String
		case "unarchive":
			set, value = "archived", ""
		default:
			return Refused("Ação inválida.")
		}
		if _, err := tx.Exec("INSERT OR IGNORE INTO room_threads(thread) VALUES(?)", thread); err != nil {
			return err
		}
		_, err := tx.Exec("UPDATE room_threads SET "+set+"=? WHERE thread=?", value, thread)
		return err
	})
}
