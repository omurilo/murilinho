package app

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/listen"
	"murilinho/internal/slack"
	"murilinho/internal/store"
)

func TestDMHelpAndQuota(t *testing.T) {
	root := t.TempDir()
	db, err := store.Open(root, true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(initDB(db))
	_, err = db.Exec("INSERT INTO config VALUES('offset','0')")
	must(err)
	runtime := Runtime{Root: root, DB: db}
	var log strings.Builder
	for i, text := range []string{"ajuda", "HELP", "comandos", "cota status", "fila status"} {
		log.WriteString(base.JSON(Event{"kind": "request", "user": event.Owner, "channel": event.BotDM, "thread_ts": "1", "ts": string(rune('2' + i)), "text": text}) + "\n")
	}
	must(os.WriteFile(filepath.Join(root, "events.log"), []byte(log.String()), 0600))
	must(runtime.intake())
	must(runtime.intake())
	ctx := context.Background()
	sent := 0
	send := func(ctx context.Context, p slack.Post) (slack.Receipt, error) {
		if p.Channel != event.BotDM || p.Thread != "1" {
			t.Fatal("wrong destination")
		}
		if sent < 3 {
			if len(p.Blocks) < 5 || p.Blocks[0].Str("type") != "header" {
				t.Fatal("missing native menu")
			}
			for _, spec := range dmCommands {
				if !strings.Contains(p.Text, spec.usage) {
					t.Fatal(spec.key)
				}
			}
		} else if sent == 3 {
			if !strings.Contains(p.Text, "Em execução") || strings.Contains(p.Text, "restantes") {
				t.Fatal("queue")
			}
		} else if !strings.Contains(p.Text, "11% restantes") || strings.Contains(p.Text, "Em execução") {
			t.Fatal("quota")
		}
		sent++
		return slack.Receipt{OK: true, TS: "12"}, nil
	}
	deliver := func() {
		ok, err := deliverOne(ctx, db, send, time.Now)
		must(err)
		if !ok {
			t.Fatal("missing receipt")
		}
	}
	for range 4 {
		deliver()
	}
	reads := 0
	read := func(context.Context, string, []string) Event {
		reads++
		must(store.Tx(db, func(tx *sql.Tx) error {
			_, err := tx.Exec("UPDATE config SET value=value WHERE key='motor'")
			return err
		}))
		return Event{"rateLimits": Event{"primary": Event{"windowDurationMins": 10080, "usedPercent": 89}}}
	}
	must(runtime.completeQuota(ctx, read))
	must(runtime.completeQuota(ctx, read))
	deliver()
	var n int
	must(db.QueryRow("SELECT count(*) FROM job_runs").Scan(&n))
	if n != 0 || reads != 2 || sent != 5 {
		t.Fatal(n, reads, sent)
	}
}
func TestQuotaFallbacks(t *testing.T) {
	now := time.Unix(100, 0).UTC()
	windows := Event{"primary": Event{"usedPercent": 100, "windowDurationMins": 300, "resetsAt": 3600}, "secondary": Event{"usedPercent": 12.5, "windowDurationMins": 10080, "resetsAt": 86400}}
	report := quotaText("codex", Event{"rateLimitsByLimitId": Event{"codex": windows}}, []string{"claude: pausa", "codex: pausa"}, now)
	for _, s := range []string{"5 h · 0%", "Semanal · 87,5%", "01/01 às 01h00", "02/01 às 00h00", "codex: pausa"} {
		if !strings.Contains(report, s) {
			t.Fatal(report)
		}
	}
	if strings.Contains(report, "claude") {
		t.Fatal("cross provider")
	}
	for _, data := range []Event{nil, {"usedPercent": "0"}, {"usedPercent": -2}, {"usedPercent": 10, "resetsAt": 20}} {
		got := quotaText("codex", Event{"rateLimits": Event{"primary": data}}, nil, now)
		if !strings.Contains(got, "indisponível") || strings.Contains(got, "%") {
			t.Fatal(got)
		}
	}
	if strings.Contains(quotaText("claude", Event{"rateLimits": windows}, nil, now), "%") {
		t.Fatal("wrong provider")
	}
}
func TestQuotaIsPrivate(t *testing.T) {
	db, _, _ := panelFixture(t)
	panelDo(t, db, func(tx *sql.Tx) error {
		answer, err := command(tx, 1, Event{"kind": "request", "user": event.Owner, "channel": "COTHER", "text": "<@UBOT> cota status"})
		if err != nil || !strings.Contains(answer, "DM") {
			t.Fatal(answer, err)
		}
		return err
	})
}

func TestDMMenuClick(t *testing.T) {
	oldTeam, oldApp := event.Team, event.AppID
	event.Team, event.AppID = "TTEST", "ATEST"
	defer func() { event.Team, event.AppID = oldTeam, oldApp }()
	db, dir, e := panelFixture(t)
	e["text"] = "ajuda"
	e["thread_ts"] = "123.456"
	body, _ := commandMenu(0)
	_, err := db.Exec("UPDATE jobs SET status='ready',event=?,response=? WHERE id=1", base.JSON(e), body)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var menu slack.Post
	const ts = "1777000000.123456"
	sent, err := deliverOne(ctx, db, func(_ context.Context, p slack.Post) (slack.Receipt, error) {
		menu = p
		return slack.Receipt{OK: true, TS: ts}, nil
	}, time.Now)
	if err != nil || !sent || len(menu.Blocks) > 50 {
		t.Fatal("invalid menu", err)
	}
	var picked Event
	n := 0
	for _, row := range menu.Blocks {
		for _, b := range base.Items(row["elements"]) {
			n++
			cmd := b.Str("value")
			if b.Has("confirm") == strings.HasSuffix(cmd, " status") {
				t.Fatal("invalid confirmation", cmd)
			}
			b["block_id"] = row["block_id"]
			b["action_ts"] = slack.Stamp(time.Now())
			payload := Event{"type": "block_actions", "team": Event{"id": event.Team}, "api_app_id": event.AppID, "user": Event{"id": event.Owner}, "channel": Event{"id": event.BotDM}, "message": Event{"ts": ts, "user": event.BotUser}, "container": Event{"type": "message", "channel_id": event.BotDM, "message_ts": ts}, "actions": []Event{b}}
			if click := menuClick(ctx, db, payload); click.Str("text") != cmd || event.Thread(click) != event.Thread(e) || click.Str("channel") != event.BotDM {
				t.Fatal("unroutable", cmd)
			}
			if cmd == "fila status" {
				picked = payload
			}
		}
	}
	if n != 45 || picked == nil {
		t.Fatal("wrong actions", n)
	}
	for _, field := range []string{"user", "channel", "team", "message", "api_app_id", "container"} {
		bad := base.Parse(base.JSON(picked))
		delete(bad, field)
		if menuClick(ctx, db, bad) != nil {
			t.Fatal("wrong origin", field)
		}
	}
	for key, value := range map[string]string{"value": "autorizar #1 #2", "action_ts": "1000000000.000001", "block_id": "menu:2:queue:0", "action_id": "menu_tunnel_0"} {
		bad := base.Parse(base.JSON(picked))
		base.Items(bad["actions"])[0][key] = value
		if menuClick(ctx, db, bad) != nil {
			t.Fatal("tampered", key)
		}
	}
	if _, err = db.Exec("INSERT OR REPLACE INTO config VALUES('offset','0')"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		// A new listener does not remember the click: the queue has to.
		if err = (&listen.Watcher{Root: dir}).Emit(menuClick(ctx, db, picked)); err != nil {
			t.Fatal(err)
		}
	}
	if err = (Runtime{Root: dir, DB: db}).intake(); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = db.QueryRow("SELECT count(*) FROM jobs WHERE id!=1").Scan(&count); err != nil || count != 1 {
		t.Fatal("duplicate", count, err)
	}
	sent, err = deliverOne(ctx, db, func(_ context.Context, p slack.Post) (slack.Receipt, error) {
		if p.Channel != event.BotDM || p.Thread != event.Thread(e) || !strings.Contains(p.Text, "fila status") || !strings.Contains(p.Text, "Em execução") {
			t.Fatal("wrong reply")
		}
		return slack.Receipt{OK: true, TS: "2"}, nil
	}, time.Now)
	if err != nil || !sent {
		t.Fatal("local command missing", err)
	}
}
