package app

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"murilinho/internal/approval"
	"murilinho/internal/base"
	"murilinho/internal/engine"
	"murilinho/internal/event"
	"murilinho/internal/review"
	"murilinho/internal/slack"
	"murilinho/internal/store"
)

func TestThreadCommands(t *testing.T) {
	event := func(text string) Event {
		return Event{"kind": "request", "user": event.Owner, "channel": "CTEAM", "thread_ts": "1", "ts": "2", "via": "bot_thread", "text": text}
	}
	for text, want := range map[string]string{"help": "ai", "túnel abrir": "ai", "remoto abrir": "ai", "fila status": "ai", "conversa entre pessoas": "ignore", "ajuda aqui": "ignore"} {
		if got, _ := eventDecision(event(text)); got != want {
			t.Error(text, got)
		}
	}
	other := event("help")
	other["user"] = "UOUTRO"
	plain := event("help")
	delete(plain, "via")
	for _, e := range []Event{other, plain} {
		if got, _ := eventDecision(e); got != "ignore" {
			t.Error(e, got)
		}
	}
	db, _, _ := panelFixture(t)
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, text := range []string{"help", "túnel abrir", "permissão admin", "cota status"} {
		if reply, err := command(tx, 1, event(text)); err != nil || !strings.Contains(reply, "DM") {
			t.Error(text, reply, err)
		}
	}
	if store.Conf(tx, "permission_mode", engine.ModeRisk) != engine.ModeRisk {
		t.Fatal("mode changed outside the DM")
	}
}

// An approval still arrives if Slack refuses the layout, and only then.
func TestApprovalLayoutFallback(t *testing.T) {
	for code, want := range map[string]int{"invalid_blocks": 2, "channel_not_found": 1} {
		calls := 0
		r, err := slack.Send(context.Background(), func(_ context.Context, _, _ string, p map[string]any) (Event, error) {
			calls++
			if calls == 1 {
				return Event{"ok": false}, &slack.Problem{Code: code}
			}
			if p["blocks"].([]Event)[0].Str("type") != "section" {
				t.Error("not the simple version")
			}
			return Event{"ok": true, "ts": "1.1"}, nil
		}, slack.Post{Channel: "D1", Text: "x", Blocks: []Event{{"type": "rich_text"}}, Plain: []Event{{"type": "section"}}})
		if calls != want || r.OK != (want == 2) || (err == nil) != (want == 2) {
			t.Fatal(code, calls, r, err)
		}
	}
}

// Even with both layouts refused, the approval arrives as inert text.
func TestApprovalTextFallback(t *testing.T) {
	calls := 0
	r, err := slack.Send(context.Background(), func(_ context.Context, _, _ string, p map[string]any) (Event, error) {
		if calls++; calls < 3 {
			return Event{"ok": false}, &slack.Problem{Code: "invalid_blocks"}
		}
		if _, ok := p["blocks"]; ok || p["mrkdwn"] != false || p["text"] != "echo &lt;!channel&gt; &amp;&amp; autorizar #1 #2" {
			t.Error(p)
		}
		return Event{"ok": true, "ts": "1.1"}, nil
	}, slack.Post{Channel: "D1", Text: "echo <!channel> && autorizar #1 #2", Blocks: []Event{{"type": "rich_text"}}, Plain: []Event{{"type": "section"}}})
	if err != nil || !r.OK || calls != 3 {
		t.Fatal(calls, r, err)
	}
}

// The owner reads names, never raw IDs, and the text to send stays literal.
func TestApprovalNamesPeople(t *testing.T) {
	const text = "<@UJOAO00001> e <@UJOAO00001|joao>, vejam com <@UANA000001> <!here>"
	label, raw := approval.Details(approval.MessageMethod, Event{"target": "DMARIA0001", "person": "UMARIA001", "where": "Maria <@UFALSO0001>", "as": "bot", "thread": "1700000000.000002", "text": text})
	v := approval.View(label, raw, "<@UBOT> avisa a <@UMARIA001> no <#CGERAL0001>", 7, 9, 90)
	v["lead"] = "Pedido de <@ULEITOR001>, que tem acesso."
	var users []string
	shown, code := "", ""
	for _, e := range base.Items(approval.Block(v)["elements"]) {
		for _, x := range base.Items(e["elements"]) {
			switch {
			case x.Str("type") == "user":
				users = append(users, x.Str("user_id"))
			case e.Str("type") == "rich_text_preformatted":
				code += x.Str("text")
			default:
				shown += x.Str("text")
			}
		}
	}
	if got := strings.Join(users, " "); got != "ULEITOR001 UMARIA001 UMARIA001 UJOAO00001 UANA000001" {
		t.Fatal(got)
	}
	if code != text || strings.Contains(shown, "<@") || strings.Contains(shown, "MARIA0001") || !strings.Contains(shown, "Na thread: 1700000000.000002") || !strings.Contains(shown, "<#CGERAL0001>") {
		t.Fatal(shown, code)
	}
	if out := approval.Text(v); !strings.Contains(out, "Para: <@UMARIA001>\nNa thread") || strings.Contains(out, "UFALSO0001") {
		t.Fatal(out)
	}
	// A channel has no person to mention.
	label, raw = approval.Details(approval.MessageMethod, Event{"target": "CGERAL0001", "where": "#geral", "as": "bot", "text": "oi"})
	if v = approval.View(label, raw, "", 7, 9, 90); v.Str("to") != "" || v.Str("tags") != "" || !strings.Contains(approval.Text(v), "Para: #geral (CGERAL0001)") {
		t.Fatal(v)
	}
	if s := approval.Line("avisa a <@UMARIA001>", 14); s != "avisa a …" {
		t.Fatal(s)
	}
	first := review.RenewBlocks("Expirou\nPara: <@UMARIA001>", 9)[0]
	if s := base.JSON(first); !strings.Contains(s, `"user_id":"UMARIA001"`) || strings.Contains(s, "@U") {
		t.Fatal(s)
	}
}

// The delivered approval names who receives only once and keeps its buttons.
func TestApprovalNamesDestinationOnce(t *testing.T) {
	db := fixture(t)
	label, raw := approval.Details(approval.MessageMethod, Event{"target": "UMARIA001", "person": "UMARIA001", "where": "Maria", "as": "bot", "text": "oi"})
	view := approval.View(label, raw, "", 7, 9, 90)
	event := Event{"channel": event.BotDM, "kind": "system_notice", "ts": "1", "text": "", "approval_id": 9, "approval_target": "Destino: <@UMARIA001>", "approval_view": view}
	if _, err := db.Exec("INSERT INTO jobs(event_key,event,status,response,created,updated,conversation,kind) VALUES('notice:approval:9',?,'ready',?,1,1,'system:x','system_notice')", base.JSON(event), approval.Text(view)); err != nil {
		t.Fatal(err)
	}
	var post slack.Post
	if sent, err := deliverOne(context.Background(), db, func(_ context.Context, p slack.Post) (slack.Receipt, error) {
		post = p
		return slack.Receipt{OK: true, TS: "1.1"}, nil
	}, time.Now); err != nil || !sent {
		t.Fatal(sent, err)
	}
	if len(post.Blocks) != 2 || post.Blocks[1].Str("type") != "actions" || len(post.Plain) != 3 {
		t.Fatal(post.Blocks, post.Plain)
	}
}

func TestApprovalTTL(t *testing.T) {
	db := fixture(t)
	set := func(v string) (reply string, minutes int64) {
		if err := store.Tx(db, func(tx *sql.Tx) (err error) {
			reply, err = approval.SetTTL(tx, v)
			minutes = approval.Minutes(tx)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return
	}
	if reply, n := set("status"); n != 90 || !strings.Contains(reply, "1h30min") {
		t.Fatal(reply, n)
	}
	for v, want := range map[string]int64{"45": 45, "2h": 120, "1h15m": 75, "30m": 30} {
		if reply, n := set(v); n != want {
			t.Fatal(v, reply, n)
		}
	}
	set("30")
	for _, v := range []string{"4", "481", "9h", "abc"} {
		if reply, n := set(v); n != 30 || !strings.Contains(reply, "Use um prazo") {
			t.Fatal(v, reply, n)
		}
	}
	for text, want := range map[string]string{"prazo": "", "prazo status": "status", "prazo 90": "90", "prazo 1h30m": "1h30m"} {
		if m := approval.TTLCmd.FindStringSubmatch(text); m == nil || m[1] != want {
			t.Fatal(text, m)
		}
	}
	if approval.TTLCmd.MatchString("prazo de entrega") {
		t.Fatal("texto comum tratado como comando")
	}
}

// Slack refuses the whole message when any of these limits is passed.
func TestButtonLimits(t *testing.T) {
	size := func(v any) int { return len([]rune(base.Map(v).Str("text"))) }
	check := func(blocks []Event) {
		t.Helper()
		seen := 0
		for _, b := range blocks {
			for _, x := range base.Items(b["elements"]) {
				if x.Str("type") != "button" {
					continue
				}
				seen++
				c := base.Map(x["confirm"])
				if size(x["text"]) > 75 || size(c["title"]) > 100 || size(c["text"]) > 300 || size(c["confirm"]) > 30 || size(c["deny"]) > 30 {
					t.Errorf("%s: %d %d %d", x.Str("action_id"), size(x["text"]), size(c["title"]), size(c["text"]))
				}
			}
		}
		if seen == 0 {
			t.Error("no buttons checked")
		}
	}
	check(approval.Buttons("x", "", 999999999, true, true))
	check(approval.Buttons("x", "", 999999999, false, false))
	_, menu := commandMenu(1)
	check(menu)
}
