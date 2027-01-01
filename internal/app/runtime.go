package app

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

//go:embed assets/schema.sql
var schema string

//go:embed web/monitor.html
var monitorHTML string

//go:embed assets/persona.md
var defaultPersona string

var botUser, botAppID, agentName = "UBOT", "", "Murilinho"
var slackTeam string

func unixNow() float64 { return float64(time.Now().UnixNano()) / 1e9 }
func obj(v any) Event {
	switch x := v.(type) {
	case Event:
		return x
	case map[string]any:
		return Event(x)
	}
	return Event{}
}
func jsonText(v any) string { b, _ := json.Marshal(v); return string(b) }

var sensitiveText = regexp.MustCompile("(?i)(xox[baprs]-|xapp-|sk-[a-z0-9]|bearer[[:space:]]|(?:token|secret|senha|password|api[_ -]?key|authorization|x-[a-z0-9-]+-auth)[[:space:]]*[=:][[:space:]]*[^[:space:]]+|eyJ[A-Za-z0-9_-]+[.][A-Za-z0-9_-]+[.]|-----BEGIN .*PRIVATE KEY|[a-z0-9_+/=-]{48,})")

func safeText(s string, n int) string {
	if sensitiveText.MatchString(s) {
		return "[conteúdo sensível omitido]"
	}
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}
func initDB(db *sql.DB) error {
	if err := migrate(db, migrations); err != nil {
		return err
	}
	if _, err := db.Exec("INSERT OR IGNORE INTO config VALUES('motor','codex'),('workers','8'),('review_notification_since',?)", unixNow()); err != nil {
		return err
	}
	return initScheduler(db)
}
func openStore(root string, create bool) (*sql.DB, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	mode := "rw"
	if create {
		mode = "rwc"
	}
	u := url.URL{Scheme: "file", Path: filepath.Join(root, "engine.sqlite3"), RawQuery: "mode=" + mode + "&_pragma=busy_timeout(15000)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_txlock=immediate"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(12)
	if err = db.Ping(); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}
func transaction(db *sql.DB, fn func(*sql.Tx) error) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

type identity struct{ Owner, Bot, DM, Self, Team, App, Name string }

var slackID = regexp.MustCompile("^[A-Z][A-Z0-9]+$")

func (i identity) install() error {
	for _, v := range []string{i.Owner, i.Bot, i.DM, i.Team} {
		if !slackID.MatchString(v) {
			return errors.New("identidade Slack inválida")
		}
	}
	if i.Owner == i.Bot || !strings.HasPrefix(i.DM, "D") {
		return errors.New("identidade Slack inconsistente")
	}
	owner, botUser, botDM, selfDM, botAppID, agentName = i.Owner, i.Bot, i.DM, i.Self, i.App, i.Name
	slackTeam = i.Team
	mention = regexp.MustCompile("<@" + botUser + "([|][^>]+)?>")
	return nil
}
func loadIdentity(root string) error {
	data, err := os.ReadFile(filepath.Join(root, "identity.json"))
	if err != nil {
		return errors.New("execute setup neste perfil")
	}
	var id identity
	if json.Unmarshal(data, &id) != nil {
		return errors.New("perfil inválido")
	}
	return id.install()
}

type profileSlack interface {
	Call(context.Context, string, map[string]any) (Event, error)
	UserRead(context.Context, string, map[string]any) (Event, error)
	DiscoverSelf(context.Context, string) (string, error)
}

func setup(ctx context.Context, root string) error {
	return setupWith(ctx, root, Slack{Root: root})
}
func setupWith(ctx context.Context, root string, s profileSlack) error {
	bot, err := s.Call(ctx, "auth.test", nil)
	if err != nil {
		return errors.New("não foi possível validar o bot Slack")
	}
	user, err := s.UserRead(ctx, "auth.test", nil)
	if err != nil || bot.str("team_id") != user.str("team_id") || user.has("bot_id") || !bot.has("bot_id") {
		return errors.New("confira as identidades do bot e do usuário no mesmo workspace")
	}
	dm, err := s.Call(ctx, "conversations.open", map[string]any{"users": user.str("user_id")})
	if err != nil {
		return errors.New("falha ao identificar a DM do bot")
	}
	id := identity{Owner: user.str("user_id"), Bot: bot.str("user_id"), Team: bot.str("team_id"), DM: obj(dm["channel"]).str("id"), Name: bot.str("user"), App: bot.str("app_id")}
	if id.Name == "" {
		id.Name = "Murilinho"
	}
	id.Self, _ = s.DiscoverSelf(ctx, id.Owner)
	if id.App == "" {
		if result, err := s.Call(ctx, "bots.info", Event{"bot": bot.str("bot_id")}); err == nil {
			id.App = obj(result["bot"]).str("app_id")
		}
	}
	if id.App == "" && id.DM != "" {
		// Some installations expose the app identity only on our own posts.
		if recent, err := s.Call(ctx, "conversations.history", Event{"channel": id.DM, "limit": 15}); err == nil {
			id.App = ownPostApp(recent, id.Bot, bot.str("bot_id"))
		}
	}
	path := filepath.Join(root, "identity.json")
	if data, err := os.ReadFile(path); err == nil {
		var old identity
		if json.Unmarshal(data, &old) != nil || old.Team != id.Team || old.Owner != id.Owner || old.Bot != id.Bot || old.DM != id.DM {
			return errors.New("perfil de outro usuário ou app. Use um diretório novo")
		}
		if old.Self != "" {
			id.Self = old.Self
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if err = id.install(); err != nil {
		return err
	}
	fresh := !exists(filepath.Join(root, "engine.sqlite3"))
	db, err := openStore(root, true)
	if err != nil {
		return err
	}
	defer db.Close()
	if err = initDB(db); err != nil {
		return err
	}
	if fresh {
		// Who is starting sees every action first and relaxes it later.
		if _, err = db.Exec("INSERT OR IGNORE INTO config VALUES('permission_mode',?)", modeAsk); err != nil {
			return err
		}
	}
	var conflicts int
	if err = db.QueryRow("SELECT count(*) FROM jobs WHERE kind='request' AND json_extract(event,'$.user') IS NOT NULL AND json_extract(event,'$.user')!=?", id.Owner).Scan(&conflicts); err != nil || conflicts != 0 {
		return errors.New("autoria do histórico incompatível com o perfil")
	}
	if err = transaction(db, func(tx *sql.Tx) error {
		var previous string
		err := tx.QueryRow("SELECT value FROM config WHERE key='go_identity'").Scan(&previous)
		key := id.Team + ":" + id.Owner + ":" + id.Bot + ":" + id.DM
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
	if id.Self == "" {
		_ = db.QueryRow("SELECT json_extract(event,'$.channel') FROM jobs WHERE kind='system_notice' ORDER BY id DESC LIMIT 1").Scan(&id.Self)
	}
	if !exists(filepath.Join(root, "engine.enabled")) {
		if err = os.MkdirAll(filepath.Join(root, "work"), 0700); err != nil {
			return err
		}
	}
	if err = watchSave(path, id); err != nil {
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
	fmt.Println("Perfil conectado. Personalize", filepath.Join(root, "PERSONA.md"))
	return nil
}

func ownPostApp(recent Event, user, bot string) string {
	if user == "" || bot == "" {
		return ""
	}
	for _, m := range slackItems(recent["messages"]) {
		if m.str("user") != user || m.str("bot_id") != bot {
			continue
		}
		for _, app := range []string{m.str("app_id"), obj(m["bot_profile"]).str("app_id")} {
			if strings.HasPrefix(app, "A") && slackID.MatchString(app) {
				return app
			}
		}
	}
	return ""
}
