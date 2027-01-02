package approval

import (
	"strings"
	"testing"

	"murilinho/internal/base"
	"murilinho/internal/engine"
)

func TestApprovalNotice(t *testing.T) {
	secret := strings.Repeat("aB3", 8)
	label, raw := Details(engine.ClaudeTool, Event{"tool_name": "Bash", "tool_use_id": "t", "cwd": "/tmp", "input": Event{"command": "deploy --token " + secret, "description": "Publicar\n a versão"}})
	msg := Notice(label, raw, "<@UBOT> sobe a versão nova", 7, 9, 90)
	for _, want := range []string{"Pedido #7", "Aprovação #9", "Pedido: sobe a versão nova", "Motivo, segundo o motor: Publicar a versão", "deploy", "ocultos", "autorizar #7 #9", "Expira em 1h30min."} {
		if !strings.Contains(msg, want) {
			t.Errorf("missing %q in %q", want, msg)
		}
	}
	if strings.Contains(msg, secret) {
		t.Fatal("leaked secret")
	}
	label, raw = Details(engine.ClaudeTool, Event{"tool_name": "Bash", "tool_use_id": "t", "cwd": "/tmp", "input": Event{"command": strings.Repeat("echo um; ", 400)}})
	if msg = Notice(label, raw, "", 1, 2, 15); len([]rune(msg)) > 2900 || !strings.Contains(msg, "caracteres, veja no painel") {
		t.Fatal("long action must be cut visibly")
	}
	label, raw = Details(engine.ClaudeTool, Event{"tool_name": "mcp__x__send", "tool_use_id": "t", "cwd": "/tmp", "input": Event{"text": "oi"}})
	if msg = Notice(label, raw, "x", 1, 2, 120); !strings.Contains(msg, `{"text":"oi"}`) || !strings.Contains(msg, "Expira em 2h.") {
		t.Fatal(msg)
	}
}

func TestApprovalCard(t *testing.T) {
	card := func(name string, in Event) (Event, string) {
		label, raw := Details(engine.ClaudeTool, Event{"tool_name": name, "tool_use_id": "t", "cwd": "/tmp", "input": in})
		v := View(label, raw, "<@UBOT> sobe a versão", 7, 9, 90)
		block := Block(v)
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
		if v.Str("title") == "" || !strings.Contains(Text(v), code) {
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
