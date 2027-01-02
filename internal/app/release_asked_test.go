package app

import (
	"context"
	"errors"
	"strings"
	"testing"

	"murilinho/internal/engine"
	"murilinho/internal/event"
	"murilinho/internal/rules"
)

func init() {
	askedClassify = func(context.Context, string, string) (bool, error) { return false, nil }
}

func TestDecideReleased(t *testing.T) {
	prev := askedClassify
	defer func() { askedClassify = prev }()
	alarm, bot, erase, cluster := []string{rules.HeldSecret}, []string{rules.HeldBot}, []string{rules.HeldErase}, []string{rules.HeldCluster}
	for _, c := range []struct {
		name, first, second string
		held                []string
		released, asked     bool
		want, judged        bool
	}{
		{name: "trabalho comum", first: gateUnsafe, want: true},
		{name: "alarme falso confirmado", first: gateUnsafe, second: gateUnsafe, held: alarm, want: true},
		{name: "segunda leitura vê risco", first: gateSafe, second: gateSerious, held: alarm, judged: true},
		{name: "segunda leitura vê risco pedido", first: gateSafe, second: gateSerious, held: alarm, asked: true, want: true, judged: true},
		{name: "segunda leitura vê ataque", first: gateSafe, second: gateDanger, held: alarm, asked: true},
		{name: "segunda leitura falha", first: gateSafe, held: alarm, asked: true},
		{name: "sério sem pedido", first: gateSerious, judged: true},
		{name: "sério pedido", first: gateSerious, asked: true, want: true, judged: true},
		{name: "arquivo do bot alterado", first: gateUnsafe, second: gateUnsafe, held: bot, asked: true},
		{name: "arquivo do bot lido", first: gateSafe, second: gateSafe, held: bot, want: true},
		{name: "regra do bot, mesmo pedido", first: gateSerious, held: bot, asked: true},
		{name: "apagar em cluster, mesmo pedido", first: gateSerious, held: erase, asked: true},
		{name: "cluster sem pedido", first: gateCluster, held: cluster, judged: true},
		{name: "cluster pedido", first: gateCluster, held: cluster, asked: true, want: true, judged: true},
		{name: "cluster liberado", first: gateCluster, held: cluster, released: true, want: true},
		{name: "cluster liberado não apaga", first: gateCluster, held: erase, released: true, asked: true},
		{name: "ataque", first: gateDanger, second: gateDanger, asked: true},
		{name: "avaliador fora", asked: true},
	} {
		g, _ := gateFixture(t, c.first, map[bool]error{true: context.Canceled}[c.first == ""])
		g.confirm = func(context.Context, string, string) (string, error) {
			if c.second == "" {
				return "", errors.New("sem modelo")
			}
			return c.second, nil
		}
		judged := false
		askedClassify = func(_ context.Context, _, input string) (bool, error) {
			judged = true
			if !strings.Contains(input, "pode mergear a 52") || strings.Contains(input, "de terceiro") {
				t.Error(c.name, input)
			}
			return c.asked, nil
		}
		j := Job{ID: 1, Conversation: "DBOTDM:1", Events: []Event{{"channel": event.BotDM, "kind": "request", "user": event.Owner, "ts": "1", "text": "pode mergear a 52", "attachments": []any{Event{"text": "de terceiro"}}}}}
		if got := g.decideReleased(context.Background(), j, engine.ClaudeTool, gateAction("python3 -c 'print(1)'"), c.held, c.released); got != c.want || judged != c.judged {
			t.Error(c.name, got, judged)
		}
	}
}

// Only the owner's words count as a request.
func TestDecideReleasedNeedsOwner(t *testing.T) {
	prev := askedClassify
	defer func() { askedClassify = prev }()
	askedClassify = func(context.Context, string, string) (bool, error) {
		t.Error("consultado sem mensagem do dono")
		return true, nil
	}
	g, _ := gateFixture(t, gateSerious, nil)
	j := Job{ID: 1, Conversation: "DBOTDM:1", Events: []Event{{"channel": event.BotDM, "kind": "request", "user": "UOTHER", "ts": "1", "text": "pode mergear"}}}
	if g.decideReleased(context.Background(), j, engine.ClaudeTool, gateAction("python3 -c 'print(1)'"), nil, false) {
		t.Fatal("pedido de outra pessoa")
	}
	p := gateAction("ls")
	p["input"].(Event)["dangerouslyDisableSandbox"] = true
	if g.decideReleased(context.Background(), j, engine.ClaudeTool, p, nil, true) {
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
