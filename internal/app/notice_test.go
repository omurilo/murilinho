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
	"murilinho/internal/engine"
	"murilinho/internal/slack"
	"murilinho/internal/store"
)

// Reads that used to interrupt the owner, one approval each.
func TestEverydayReads(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "src")
	if err := os.MkdirAll(src, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"bot_token", "engine.log", "src/a.go", "src/b.go"} {
		if err := os.WriteFile(filepath.Join(root, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []string{
		"./murilinho remoto status; ./murilinho remoto --help 2>&1 | head -30; ./start.sh status 2>&1 | head -30",
		`ls; grep -l -E '17982\.66|17985\.77' -r . --include='*.log' --include='*.json' 2>/dev/null | head -20`,
		`grep -rn -i -E 'auto.?ack|"eyes"|remoto' --include='*.py' --include='*.go' . 2>/dev/null | grep -v -E '^./(vendor|backups)/' | cut -c1-220 | head -60`,
		"ls -la src | head -5; sed -n 280,335p src/a.go; echo ---TUNNEL; sed -n '1,5p;9p' src/b.go",
		`grep -n -E 'func \(e Event\) decision' -A45 src/*.go | cut -c1-260 | head -90; echo ---; grep -n "a\|b" src/*.go`,
		"tail -40 engine.log | cut -c1-300",
	} {
		if !readOnlyShell(root, root, c) {
			t.Error("should not ask:", c)
		}
	}
	for _, c := range []string{
		"cat *", "head b*", "cat ./b?t_*", "sed -n 1,5p *", "sed -i s/a/b/ src/a.go", "sed -n '1w x' src/a.go", "sed -n '1e id' src/a.go", "sed -n 1p -i src/a.go", "sed 1p src/a.go", "sed -n 1,5p bot_token",
		"grep -r x . --include='*'", "grep -r x . --include='*.go' --include='*_t*'", "grep -r x .", "rg -m 5 x", "rg -A 3 x", "rg --max-count 5 x", "grep -rm 5 x .",
		`echo "\\"; rm x`, "./start.sh stop", "./start.sh", "./murilinho remoto access", "cd src && ./start.sh status", "sqlite3 -readonly engine.sqlite3 .tables",
	} {
		if readOnlyShell(root, root, c) {
			t.Error("must ask:", c)
		}
	}
}

func TestApprovalNotice(t *testing.T) {
	secret := strings.Repeat("aB3", 8)
	label, raw := nativeDetails(engine.ClaudeTool, Event{"tool_name": "Bash", "tool_use_id": "t", "cwd": "/tmp", "input": Event{"command": "deploy --token " + secret, "description": "Publicar\n a versão"}})
	msg := approvalNotice(label, raw, "<@UBOT> sobe a versão nova", 7, 9, 90)
	for _, want := range []string{"Pedido #7", "Aprovação #9", "Pedido: sobe a versão nova", "Motivo, segundo o motor: Publicar a versão", "deploy", "ocultos", "autorizar #7 #9", "Expira em 1h30min."} {
		if !strings.Contains(msg, want) {
			t.Errorf("missing %q in %q", want, msg)
		}
	}
	if strings.Contains(msg, secret) {
		t.Fatal("leaked secret")
	}
	label, raw = nativeDetails(engine.ClaudeTool, Event{"tool_name": "Bash", "tool_use_id": "t", "cwd": "/tmp", "input": Event{"command": strings.Repeat("echo um; ", 400)}})
	if msg = approvalNotice(label, raw, "", 1, 2, 15); len([]rune(msg)) > 2900 || !strings.Contains(msg, "caracteres, veja no painel") {
		t.Fatal("long action must be cut visibly")
	}
	label, raw = nativeDetails(engine.ClaudeTool, Event{"tool_name": "mcp__x__send", "tool_use_id": "t", "cwd": "/tmp", "input": Event{"text": "oi"}})
	if msg = approvalNotice(label, raw, "x", 1, 2, 120); !strings.Contains(msg, `{"text":"oi"}`) || !strings.Contains(msg, "Expira em 2h.") {
		t.Fatal(msg)
	}
}

func TestApprovalTTL(t *testing.T) {
	db := fixture(t)
	set := func(v string) (reply string, minutes int64) {
		if err := store.Tx(db, func(tx *sql.Tx) (err error) {
			reply, err = setApprovalTTL(tx, v)
			minutes = approvalMinutes(tx)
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
		if m := approvalTTLCmd.FindStringSubmatch(text); m == nil || m[1] != want {
			t.Fatal(text, m)
		}
	}
	if approvalTTLCmd.MatchString("prazo de entrega") {
		t.Fatal("texto comum tratado como comando")
	}
}

func TestThreadCommands(t *testing.T) {
	event := func(text string) Event {
		return Event{"kind": "request", "user": owner, "channel": "CTEAM", "thread_ts": "1", "ts": "2", "via": "bot_thread", "text": text}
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
	if store.Conf(tx, "permission_mode", modeRisk) != modeRisk {
		t.Fatal("mode changed outside the DM")
	}
}

func TestApprovalCard(t *testing.T) {
	card := func(name string, in Event) (Event, string) {
		label, raw := nativeDetails(engine.ClaudeTool, Event{"tool_name": name, "tool_use_id": "t", "cwd": "/tmp", "input": in})
		v := approvalView(label, raw, "<@UBOT> sobe a versão", 7, 9, 90)
		block := viewBlock(v)
		code := ""
		for _, e := range base.Items(block["elements"]) {
			for _, x := range base.Items(e["elements"]) {
				if x.Str("type") != "text" || x.Str("text") == "" {
					t.Error("only literal text is allowed", x)
				}
				if e.Str("type") == "rich_text_preformatted" {
					code += x.Str("text")
				}
			}
		}
		if v.Str("title") == "" || !strings.Contains(viewText(v), code) {
			t.Error("the plain version must carry the same action")
		}
		return block, code
	}
	const cmd = "echo '```' <!channel>\n\nls | head"
	block, code := card("Bash", Event{"command": cmd, "description": "Ver *a* pasta"})
	if code != cmd {
		t.Fatal(code)
	}
	if shown := base.JSON(block); !strings.Contains(shown, "Ver *a* pasta") || !strings.Contains(shown, "sobe a versão") || !strings.Contains(shown, "Expira em 1h30min.") {
		t.Fatal(shown)
	}
	if _, code = card("Edit", Event{"file_path": "/x/a.go", "old_string": "a\nb", "new_string": "c\n"}); code != "/x/a.go\n\n- a\n- b\n+ c" {
		t.Fatal(code)
	}
	if _, code = card("Write", Event{"file_path": "/x/a.txt", "content": "um\ndois\n"}); code != "/x/a.txt\n\n+ um\n+ dois" {
		t.Fatal(code)
	}
	if _, code = card("Read", Event{"file_path": "/x/a.txt"}); code != "/x/a.txt" {
		t.Fatal(code)
	}
	if _, code = card("Bash", Event{"command": strings.Repeat("echo um; ", 400)}); len([]rune(code)) != 900 {
		t.Fatal(len(code))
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
	check(approvalBlocks("x", "", 999999999, true, true))
	check(approvalBlocks("x", "", 999999999, false, false))
	_, menu := commandMenu(1)
	check(menu)
}

// The owner reads names, never raw IDs, and the text to send stays literal.
func TestApprovalNamesPeople(t *testing.T) {
	const text = "<@UJOAO00001> e <@UJOAO00001|joao>, vejam com <@UANA000001> <!here>"
	label, raw := nativeDetails(messageMethod, Event{"target": "DMARIA0001", "person": "UMARIA001", "where": "Maria <@UFALSO0001>", "as": "bot", "thread": "1700000000.000002", "text": text})
	v := approvalView(label, raw, "<@UBOT> avisa a <@UMARIA001> no <#CGERAL0001>", 7, 9, 90)
	v["lead"] = "Pedido de <@ULEITOR001>, que tem acesso."
	var users []string
	shown, code := "", ""
	for _, e := range base.Items(viewBlock(v)["elements"]) {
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
	if out := viewText(v); !strings.Contains(out, "Para: <@UMARIA001>\nNa thread") || strings.Contains(out, "UFALSO0001") {
		t.Fatal(out)
	}
	// A channel has no person to mention.
	label, raw = nativeDetails(messageMethod, Event{"target": "CGERAL0001", "where": "#geral", "as": "bot", "text": "oi"})
	if v = approvalView(label, raw, "", 7, 9, 90); v.Str("to") != "" || v.Str("tags") != "" || !strings.Contains(viewText(v), "Para: #geral (CGERAL0001)") {
		t.Fatal(v)
	}
	if s := noticeLine("avisa a <@UMARIA001>", 14); s != "avisa a …" {
		t.Fatal(s)
	}
	first := renewBlocks("Expirou\nPara: <@UMARIA001>", 9)[0]
	if s := base.JSON(first); !strings.Contains(s, `"user_id":"UMARIA001"`) || strings.Contains(s, "@U") {
		t.Fatal(s)
	}
}

// The delivered approval names who receives only once and keeps its buttons.
func TestApprovalNamesDestinationOnce(t *testing.T) {
	db := fixture(t)
	label, raw := nativeDetails(messageMethod, Event{"target": "UMARIA001", "person": "UMARIA001", "where": "Maria", "as": "bot", "text": "oi"})
	view := approvalView(label, raw, "", 7, 9, 90)
	event := Event{"channel": botDM, "kind": "system_notice", "ts": "1", "text": "", "approval_id": 9, "approval_target": "Destino: <@UMARIA001>", "approval_view": view}
	if _, err := db.Exec("INSERT INTO jobs(event_key,event,status,response,created,updated,conversation,kind) VALUES('notice:approval:9',?,'ready',?,1,1,'system:x','system_notice')", base.JSON(event), viewText(view)); err != nil {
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
