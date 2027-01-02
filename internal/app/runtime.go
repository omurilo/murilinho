package app

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"murilinho/internal/base"
	"murilinho/internal/engine"
	"murilinho/internal/event"
	"murilinho/internal/slack"
	"murilinho/internal/store"
)

//go:embed assets/persona.md
var defaultPersona string

// Event is what Slack sent, with what the controller noted about it.
type Event = base.Object

func obj(v any) Event {
	switch x := v.(type) {
	case Event:
		return x
	case map[string]any:
		return Event(x)
	}
	return Event{}
}

func initDB(db *sql.DB) error {
	if err := store.Migrate(db); err != nil {
		return err
	}
	if _, err := db.Exec("INSERT OR IGNORE INTO config VALUES('motor','codex'),('workers','8'),('review_notification_since',?)", store.Now()); err != nil {
		return err
	}
	return initScheduler(db)
}

type profileSlack interface {
	Call(context.Context, string, map[string]any) (Event, error)
	UserRead(context.Context, string, map[string]any) (Event, error)
	DiscoverSelf(context.Context, string) (string, error)
}

func setup(ctx context.Context, root string) error {
	return setupWith(ctx, root, slack.Client{Root: root})
}
func setupWith(ctx context.Context, root string, s profileSlack) error {
	bot, err := s.Call(ctx, "auth.test", nil)
	if err != nil {
		return errors.New("não foi possível validar o bot Slack")
	}
	user, err := s.UserRead(ctx, "auth.test", nil)
	if err != nil || bot.Str("team_id") != user.Str("team_id") || user.Has("bot_id") || !bot.Has("bot_id") {
		return errors.New("confira as identidades do bot e do usuário no mesmo workspace")
	}
	dm, err := s.Call(ctx, "conversations.open", map[string]any{"users": user.Str("user_id")})
	if err != nil {
		return errors.New("falha ao identificar a DM do bot")
	}
	id := event.Identity{Owner: user.Str("user_id"), Bot: bot.Str("user_id"), Team: bot.Str("team_id"), DM: obj(dm["channel"]).Str("id"), Name: bot.Str("user"), App: bot.Str("app_id")}
	if id.Name == "" {
		id.Name = "Murilinho"
	}
	id.Self, _ = s.DiscoverSelf(ctx, id.Owner)
	if id.App == "" {
		if result, err := s.Call(ctx, "bots.info", Event{"bot": bot.Str("bot_id")}); err == nil {
			id.App = obj(result["bot"]).Str("app_id")
		}
	}
	if id.App == "" && id.DM != "" {
		// Some installations expose the app identity only on our own posts.
		if recent, err := s.Call(ctx, "conversations.history", Event{"channel": id.DM, "limit": 15}); err == nil {
			id.App = ownPostApp(recent, id.Bot, bot.Str("bot_id"))
		}
	}
	if err = install(root, id); err != nil {
		return err
	}
	fmt.Println("Perfil conectado. Personalize", filepath.Join(root, "PERSONA.md"))
	return nil
}

// setupPanel creates a profile that is used only in the panel. Nothing here
// needs a connection.
func setupPanel(root string) error {
	return install(root, event.PanelIdentity())
}

// install keeps the identity and creates what the profile needs. A profile of
// the panel may become a Slack one. The opposite, or another person, may not.
func install(root string, id event.Identity) (err error) {
	connect := false
	path := filepath.Join(root, "identity.json")
	if data, err := os.ReadFile(path); err == nil {
		var old event.Identity
		if json.Unmarshal(data, &old) != nil {
			return errors.New("perfil inválido")
		}
		connect = old.PanelOnly() && !id.PanelOnly()
		if id.PanelOnly() && !old.PanelOnly() {
			return errors.New("este perfil já usa o Slack, e o painel funciona junto. Rode panel password para conversar por lá")
		}
		if !connect && old.Key() != id.Key() {
			return errors.New("perfil de outro usuário ou app. Use um diretório novo")
		}
		if old.Self != "" {
			id.Self = old.Self
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if err = id.Install(); err != nil {
		return err
	}
	fresh := !base.Exists(filepath.Join(root, "engine.sqlite3"))
	db, err := store.Open(root, true)
	if err != nil {
		return err
	}
	defer db.Close()
	if err = initDB(db); err != nil {
		return err
	}
	if fresh {
		// Who is starting sees every action first and relaxes it later.
		if _, err = db.Exec("INSERT OR IGNORE INTO config VALUES('permission_mode',?)", engine.ModeAsk); err != nil {
			return err
		}
	}
	if connect {
		if err = store.Tx(db, func(tx *sql.Tx) error { return adoptPanel(tx, id) }); err != nil {
			return err
		}
	}
	var conflicts int
	if err = db.QueryRow("SELECT count(*) FROM jobs WHERE kind='request' AND json_extract(event,'$.user') IS NOT NULL AND json_extract(event,'$.user')!=?", id.Owner).Scan(&conflicts); err != nil || conflicts != 0 {
		return errors.New("autoria do histórico incompatível com o perfil")
	}
	if err = store.Tx(db, func(tx *sql.Tx) error {
		var previous string
		err := tx.QueryRow("SELECT value FROM config WHERE key='go_identity'").Scan(&previous)
		key := id.Key()
		if err == nil && previous != key {
			return errors.New("perfil de dados incompatível")
		}
		if err != nil && err != sql.ErrNoRows {
			return err
		}
		_, err = tx.Exec("INSERT OR IGNORE INTO config VALUES('go_identity',?),('offset','0')", key)
		return err
	}); err != nil {
		return err
	}
	if id.Self == "" && !id.PanelOnly() {
		_ = db.QueryRow("SELECT json_extract(event,'$.channel') FROM jobs WHERE kind='system_notice' ORDER BY id DESC LIMIT 1").Scan(&id.Self)
	}
	if !base.Exists(filepath.Join(root, "engine.enabled")) {
		if err = os.MkdirAll(filepath.Join(root, "work"), 0700); err != nil {
			return err
		}
	}
	if err = base.Save(path, id); err != nil {
		return err
	}
	file, err := os.OpenFile(filepath.Join(root, "PERSONA.md"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err == nil {
		_, err = file.WriteString(defaultPersona)
		file.Close()
	}
	if err != nil && !os.IsExist(err) {
		return err
	}
	return nil
}

// adoptPanel gives the history of the panel to the person and the bot of Slack,
// so the conversations, the grants and the reminders go on. The ids of the
// panel exist nowhere else. It may run again if the setup stopped in the middle.
func adoptPanel(tx *sql.Tx, id event.Identity) error {
	old := event.PanelIdentity()
	if _, err := tx.Exec("UPDATE config SET value=? WHERE key='go_identity' AND value=?", id.Key(), old.Key()); err != nil {
		return err
	}
	columns, err := store.Rows(tx, `SELECT m.name tbl,c.name col FROM sqlite_master m JOIN pragma_table_info(m.name) c
 WHERE m.type='table' AND m.name NOT LIKE 'sqlite_%' AND upper(c.type) LIKE '%TEXT%'`)
	if err != nil {
		return err
	}
	quote := func(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }
	for _, c := range columns {
		table, col := quote(c.Str("tbl")), quote(c.Str("col"))
		for _, pair := range [][2]string{{old.Owner, id.Owner}, {old.Bot, id.Bot}} {
			if _, err = tx.Exec("UPDATE "+table+" SET "+col+"=replace("+col+",?1,?2) WHERE instr("+col+",?1)>0", pair[0], pair[1]); err != nil {
				return err
			}
		}
	}
	// A watch answers in the DM, and its thread is in the panel.
	for _, q := range []string{"UPDATE agent_watches SET next=0", "UPDATE agent_thread_watch SET due=0"} {
		if _, err = tx.Exec(q); err != nil {
			return err
		}
	}
	return nil
}

func ownPostApp(recent Event, user, bot string) string {
	if user == "" || bot == "" {
		return ""
	}
	for _, m := range base.Items(recent["messages"]) {
		if m.Str("user") != user || m.Str("bot_id") != bot {
			continue
		}
		for _, app := range []string{m.Str("app_id"), obj(m["bot_profile"]).Str("app_id")} {
			if strings.HasPrefix(app, "A") && event.SlackID.MatchString(app) {
				return app
			}
		}
	}
	return ""
}
