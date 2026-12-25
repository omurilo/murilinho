package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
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
		`echo "a\"; rm x; \""`, `echo "\\"; rm x`, "./start.sh stop", "./start.sh", "./murilinho remoto access", "cd src && ./start.sh status", "sqlite3 -readonly engine.sqlite3 .tables",
	} {
		if readOnlyShell(root, root, c) {
			t.Error("must ask:", c)
		}
	}
}

func TestApprovalNotice(t *testing.T) {
	secret := strings.Repeat("aB3", 8)
	label, raw := nativeDetails(claudeTool, Event{"tool_name": "Bash", "tool_use_id": "t", "cwd": "/tmp", "input": Event{"command": "deploy --token " + secret, "description": "Publicar\n a versão"}})
	msg := approvalNotice(label, raw, "<@UBOT> sobe a versão nova", 7, 9)
	for _, want := range []string{"Pedido #7", "Aprovação #9", "Pedido: sobe a versão nova", "Motivo, segundo o motor: Publicar a versão", "deploy", "ocultos", "autorizar #7 #9"} {
		if !strings.Contains(msg, want) {
			t.Errorf("missing %q in %q", want, msg)
		}
	}
	if strings.Contains(msg, secret) {
		t.Fatal("leaked secret")
	}
	label, raw = nativeDetails(claudeTool, Event{"tool_name": "Bash", "tool_use_id": "t", "cwd": "/tmp", "input": Event{"command": strings.Repeat("echo um; ", 400)}})
	if msg = approvalNotice(label, raw, "", 1, 2); len([]rune(msg)) > 2900 || !strings.Contains(msg, "caracteres, veja no painel") {
		t.Fatal("long action must be cut visibly")
	}
	label, raw = nativeDetails(claudeTool, Event{"tool_name": "mcp__x__send", "tool_use_id": "t", "cwd": "/tmp", "input": Event{"text": "oi"}})
	if msg = approvalNotice(label, raw, "x", 1, 2); !strings.Contains(msg, `{"text":"oi"}`) {
		t.Fatal(msg)
	}
}

func TestThreadCommands(t *testing.T) {
	event := func(text string) Event {
		return Event{"kind": "request", "user": owner, "channel": "CTEAM", "thread_ts": "1", "ts": "2", "via": "bot_thread", "text": text}
	}
	for text, want := range map[string]string{"help": "ai", "túnel abrir": "ai", "remoto abrir": "ai", "fila status": "ai", "conversa entre pessoas": "ignore", "ajuda aqui": "ignore"} {
		if got, _ := event(text).decision(); got != want {
			t.Error(text, got)
		}
	}
	other := event("help")
	other["user"] = "UOUTRO"
	plain := event("help")
	delete(plain, "via")
	for _, e := range []Event{other, plain} {
		if got, _ := e.decision(); got != "ignore" {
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
	if getConf(tx, "permission_mode", modeRisk) != modeRisk {
		t.Fatal("mode changed outside the DM")
	}
}
