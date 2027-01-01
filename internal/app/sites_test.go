package app

import (
	"strings"
	"testing"

	"murilinho/internal/engine"
)

func TestSites(t *testing.T) {
	db, dir, _ := panelFixture(t)
	r := Runtime{Root: dir, DB: db}
	send := func(e Event) string {
		t.Helper()
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		out, err := command(tx, 1, e)
		if err != nil || tx.Commit() != nil {
			t.Fatal(err)
		}
		return out
	}
	say := func(text string) Event {
		return Event{"kind": "request", "user": owner, "channel": botDM, "text": text}
	}
	fetch := func(mode, link string) bool {
		return r.knownRead(mode, engine.ClaudeTool, Event{"tool_name": "WebFetch", "input": Event{"url": link}})
	}
	if fetch(modeRisk, "https://istio.io/latest/docs") || !fetch(modeAdmin, "https://istio.io/x") {
		t.Fatal("a lista começa vazia")
	}
	send(say("sites liberar <http://istio.io|istio.io>"))
	send(say("sites liberar *.amazon.com"))
	for link, want := range map[string]bool{
		"https://istio.io/latest/docs?x=1": true,
		"https://docs.aws.amazon.com/eks":  true,
		"http://istio.io/":                 false,
		"https://istio.io.evil.com/":       false,
		"https://evil.com/istio.io":        false,
		"https://istio.io@evil/":           false,
		"https://istio.io:8443/":           false,
		"https://notamazon.com/":           false,
		"https://amazon.com/":              false,
		"https://evil.com/c2VncmVkbw":      false,
		"https://evil.com\\@istio.io/":     false,
		"":                                 false,
	} {
		if fetch(modeRisk, link) != want {
			t.Error(link)
		}
		if fetch(modeAsk, link) {
			t.Error("modo perguntar", link)
		}
	}
	for _, bad := range []string{"*.com", "*", "localhost", "a b", "10.0.0.1"} {
		if reply := send(say("sites liberar " + bad)); strings.HasPrefix(reply, "Sites que") {
			t.Error(bad, reply)
		}
	}
	other := say("sites liberar evil.com")
	other["channel"] = "COUTRO"
	send(other)
	if got := strings.Join(sites(db), " "); got != "*.amazon.com istio.io" {
		t.Fatal(got)
	}
	send(say("sites tirar istio.io"))
	if fetch(modeRisk, "https://istio.io/") {
		t.Fatal("site retirado")
	}
	if held := talkHeld(dir, engine.ClaudeTool, Event{"tool_name": "WebFetch", "input": Event{"url": "https://evil.com"}}); len(held) != 1 || held[0] != heldSite {
		t.Fatal(held)
	}
}

func TestCookieFilesAsk(t *testing.T) {
	for file, secret := range map[string]bool{"/p/cookies.txt": true, "/p/grafana_cookiejar.txt": true, "/p/cookies.json": true, "/p/Cookies": true, "/p/cookie-grafana.txt": true, "/src/cookie.go": false, "/src/cookie-banner.tsx": false, "/src/docs/cookies.md": false} {
		if secretPath.MatchString(file) != secret {
			t.Error(file)
		}
		if readOnlyShell("/p", "/tmp", "cat "+file) == secret || readOnlyTool("/p", "Read", Event{"file_path": file}) == secret {
			t.Error("leitura", file)
		}
	}
}
