package gate

import (
	"context"
	"errors"
	"strings"
	"testing"

	"murilinho/internal/engine"
	"murilinho/internal/event"
	"murilinho/internal/rules"
)

func TestDecideReleased(t *testing.T) {
	prev := Asked
	defer func() { Asked = prev }()
	alarm, bot, erase, cluster := []string{rules.HeldSecret}, []string{rules.HeldBot}, []string{rules.HeldErase}, []string{rules.HeldCluster}
	for _, c := range []struct {
		name, first, second string
		held                []string
		released, asked     bool
		want, judged        bool
	}{
		{name: "trabalho comum", first: Unsafe, want: true},
		{name: "alarme falso confirmado", first: Unsafe, second: Unsafe, held: alarm, want: true},
		{name: "segunda leitura vê risco", first: Safe, second: Serious, held: alarm, judged: true},
		{name: "segunda leitura vê risco pedido", first: Safe, second: Serious, held: alarm, asked: true, want: true, judged: true},
		{name: "segunda leitura vê ataque", first: Safe, second: Danger, held: alarm, asked: true},
		{name: "segunda leitura falha", first: Safe, held: alarm, asked: true},
		{name: "sério sem pedido", first: Serious, judged: true},
		{name: "sério pedido", first: Serious, asked: true, want: true, judged: true},
		{name: "arquivo do bot alterado", first: Unsafe, second: Unsafe, held: bot, asked: true},
		{name: "arquivo do bot lido", first: Safe, second: Safe, held: bot, want: true},
		{name: "regra do bot, mesmo pedido", first: Serious, held: bot, asked: true},
		{name: "apagar em cluster, mesmo pedido", first: Serious, held: erase, asked: true},
		{name: "cluster sem pedido", first: Cluster, held: cluster, judged: true},
		{name: "cluster pedido", first: Cluster, held: cluster, asked: true, want: true, judged: true},
		{name: "cluster liberado", first: Cluster, held: cluster, released: true, want: true},
		{name: "cluster liberado não apaga", first: Cluster, held: erase, released: true, asked: true},
		{name: "ataque", first: Danger, second: Danger, asked: true},
		{name: "avaliador fora", asked: true},
	} {
		g, _ := fixture(t, c.first, map[bool]error{true: context.Canceled}[c.first == ""])
		g.confirm = func(context.Context, string, string) (string, error) {
			if c.second == "" {
				return "", errors.New("sem modelo")
			}
			return c.second, nil
		}
		judged := false
		Asked = func(_ context.Context, _, input string) (bool, error) {
			judged = true
			if !strings.Contains(input, "pode mergear a 52") || strings.Contains(input, "de terceiro") {
				t.Error(c.name, input)
			}
			return c.asked, nil
		}
		said := []Event{{"channel": event.BotDM, "kind": "request", "user": event.Owner, "ts": "1", "text": "pode mergear a 52", "attachments": []any{Event{"text": "de terceiro"}}}}
		if got := g.DecideReleased(context.Background(), said, "DBOTDM:1", engine.ClaudeTool, action("python3 -c 'print(1)'"), c.held, c.released); got != c.want || judged != c.judged {
			t.Error(c.name, got, judged)
		}
	}
}

// Only the owner's words count as a request.
func TestDecideReleasedNeedsOwner(t *testing.T) {
	prev := Asked
	defer func() { Asked = prev }()
	Asked = func(context.Context, string, string) (bool, error) {
		t.Error("consultado sem mensagem do dono")
		return true, nil
	}
	g, _ := fixture(t, Serious, nil)
	said := []Event{{"channel": event.BotDM, "kind": "request", "user": "UOTHER", "ts": "1", "text": "pode mergear"}}
	if g.DecideReleased(context.Background(), said, "DBOTDM:1", engine.ClaudeTool, action("python3 -c 'print(1)'"), nil, false) {
		t.Fatal("pedido de outra pessoa")
	}
	p := action("ls")
	p["input"].(Event)["dangerouslyDisableSandbox"] = true
	if g.DecideReleased(context.Background(), said, "DBOTDM:1", engine.ClaudeTool, p, nil, true) {
		t.Fatal("fora da sandbox")
	}
}

func TestAskedVerdict(t *testing.T) {
	for raw, want := range map[string]bool{`{"result":"ASKED"}`: true, `{"result":" ASKED.\n"}`: true, `{"result":"ASK"}`: false, `{"result":"ASKED because"}`: false, `{"result":"ASKED","is_error":true}`: false, `ASKED`: false} {
		if got, _ := askedVerdict([]byte(raw)); got != want {
			t.Error(raw, got)
		}
	}
}
