package app

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"murilinho/internal/base"
)

func TestSlackPersonalDM(t *testing.T) {
	calls := 0
	api := func(ctx context.Context, who, method string, p map[string]any) (Event, error) {
		calls++
		switch calls {
		case 1:
			if who != "bot_token" || p["oldest"] != "10.1" || p["latest"] != "10.1" || p["limit"] != 1 {
				t.Fatal("mensagem exata ausente")
			}
			return Event{"error": "channel_not_found"}, errors.New("sem acesso")
		case 2:
			if who != "token" || method != "conversations.info" {
				t.Fatal(method)
			}
			return Event{"channel": Event{"id": "DPERSONAL", "is_im": true}}, nil
		case 3:
			if method != "conversations.members" {
				t.Fatal(method)
			}
			return Event{"members": []any{"UOTHER", owner}}, nil
		case 4:
			if who != "token" || p["limit"] != 1 {
				t.Fatal(method)
			}
			return Event{"messages": []Event{{"user": owner, "ts": "10.1", "attachments": []any{Event{"title": "suporte"}}}}}, nil
		case 5:
			if who != "token" || p["limit"] != 6 || p["latest"] != "10.1" || p["inclusive"] != false {
				t.Fatal(p)
			}
			return Event{"messages": []Event{{"user": "UOTHER", "ts": "9.0", "text": "recente"}, {"user": botUser, "ts": "8.5"}, {"user": "UOTHER", "ts": "8.0", "text": "antes"}, {"ts": "11.0", "text": "posterior"}}, "response_metadata": Event{"next_cursor": "proxima"}}, nil
		default:
			t.Fatal("paginação automática")
		}
		return nil, nil
	}
	e := Event{"kind": "request", "user": owner, "channel": "DPERSONAL", "ts": "10.1"}
	rows, err := slackHistory(context.Background(), api, e, "")
	if err != nil || len(rows) != 2 || rows[0].Str("text") != "antes" || e.Str("_context_access") != "user" || e.Str("_context_last_ts") != "10.1" || !e.Has("attachments") || base.Map(e["_dm_context_next"]).Str("cursor") != "proxima" {
		t.Fatal(rows, e, err)
	}
}
func TestSlackGroupDMThread(t *testing.T) {
	msg := Event{"user": owner, "text": "<@" + botUser + "> contexto", "ts": "31.1", "thread_ts": "2.0"}
	e := watchMention(msg, "GGROUP", true)
	if !slackPersonal(e) {
		t.Fatal(e)
	}
	calls := 0
	api := func(ctx context.Context, who, method string, p map[string]any) (Event, error) {
		calls++
		switch calls {
		case 1:
			if who != "bot_token" || method != "conversations.replies" || p["ts"] != "2.0" || p["oldest"] != "31.1" {
				t.Fatal(method, p)
			}
			return Event{"error": "channel_not_found"}, errors.New("sem acesso")
		case 2:
			return Event{"channel": Event{"id": "GGROUP", "is_mpim": true}}, nil
		case 3:
			return Event{"members": []any{owner}}, nil
		case 4:
			if who != "token" || p["limit"] != 2 {
				t.Fatal(who, p)
			}
			return Event{"messages": []Event{{"ts": "2.0"}, msg}}, nil
		case 5:
			if who != "token" || p["limit"] != 6 {
				t.Fatal(who, p)
			}
			return Event{"messages": []Event{{"ts": "28.0", "text": "recente"}}, "has_more": true}, nil
		default:
			t.Fatal("leitura extra")
		}
		return nil, nil
	}
	rows, err := slackHistory(context.Background(), api, e, "")
	if err != nil || len(rows) != 1 || calls != 5 || !e.Has("_dm_context_next") {
		t.Fatal(err, calls, e)
	}
}
func TestSlackUnverifiedDM(t *testing.T) {
	for _, tc := range []struct {
		kind, user string
		expected   int
	}{{"request", owner, 3}, {"bot_dm", "UOTHER", 1}, {"request", "UOTHER", 1}} {
		calls := 0
		api := func(ctx context.Context, who, method string, p map[string]any) (Event, error) {
			calls++
			switch method {
			case "conversations.info":
				return Event{"channel": Event{"id": "DPERSONAL", "is_im": true}}, nil
			case "conversations.members":
				return Event{"members": []any{"UOTHER"}}, nil
			default:
				if who != "bot_token" {
					t.Fatal("leitura indevida")
				}
				return Event{"error": "not_in_channel"}, errors.New("sem acesso")
			}
		}
		_, err := slackHistory(context.Background(), api, Event{"kind": tc.kind, "user": tc.user, "channel": "DPERSONAL", "ts": "12.0"}, "")
		if err == nil || calls != tc.expected {
			t.Fatal(tc, calls, err)
		}
	}
}
func TestSlackNoUserSend(t *testing.T) {
	_, err := (Slack{Root: t.TempDir()}).UserRead(context.Background(), "chat.postMessage", nil)
	if err == nil || err.Error() != "slack:read_only" {
		t.Fatal(err)
	}
}
func TestSlackConfirmedRateLimit(t *testing.T) {
	calls := 0
	api := func(ctx context.Context, who, method string, p map[string]any) (Event, error) {
		calls++
		if who != "bot_token" || method != "chat.postMessage" || p["thread_ts"] != "1" || p["client_msg_id"] != "event" {
			t.Fatal(p)
		}
		return decodeSlack(&http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"17"}}})
	}
	rec, err := slackSend(context.Background(), api, SlackPost{Channel: botDM, Thread: "1", ClientID: "event", Text: "teste"})
	if err != nil || !rec.RateLimited || rec.RetryAfter != 17*time.Second || calls != 1 {
		t.Fatal(rec, err, calls)
	}
}
func TestSlackBoundedThread(t *testing.T) {
	called := 0
	api := func(ctx context.Context, who, method string, p map[string]any) (Event, error) {
		called++
		if method != "conversations.replies" || who != "bot_token" || p["oldest"] != "2" || p["ts"] != "1" {
			t.Fatal(p)
		}
		if called == 1 {
			return Event{"messages": []Event{{"user": "UOTHER", "ts": "2"}, {"user": "UOTHER", "ts": "3", "text": strings.Repeat("á", 4500)}}, "response_metadata": Event{"next_cursor": "more"}}, nil
		}
		if p["cursor"] != "more" {
			t.Fatal(p)
		}
		return Event{"messages": []Event{{"user": owner, "ts": "4", "files": []any{Event{"title": "documento"}}}}}, nil
	}
	e := Event{"kind": "request", "user": owner, "channel": botDM, "ts": "4", "thread_ts": "1"}
	rows, err := slackHistory(context.Background(), api, e, "2")
	if err != nil || called != 2 || len(rows) != 1 || len([]rune(rows[0].Str("text"))) != 4000 || !e.Has("files") {
		t.Fatal(err, called, len(rows))
	}
}

// The person answers in the main box, and Slack opens a thread with only that.
func TestSlackGuestDMContext(t *testing.T) {
	sent := Event{"user": botUser, "bot_id": "B1", "ts": "1000000.0", "text": "O serviço precisa subir a versão"}
	fail := false
	api := func(ctx context.Context, who, method string, p map[string]any) (Event, error) {
		if who != "bot_token" || p["channel"] != "DOTHER" || p["latest"] != "1000300.0" {
			t.Fatal(who, method, p)
		}
		if method == "conversations.history" {
			if fail {
				return Event{"error": "internal_error"}, errors.New("falha")
			}
			return Event{"messages": []Event{{"user": "UOTHER", "ts": "1000299.0", "text": "Fala"}, {"user": "UOTHER", "ts": "1000100.0", "text": "outra", "latest_reply": "1000200.0"}, sent}}, nil
		}
		if p["ts"] == "1000100.0" {
			return Event{"messages": []Event{{"user": "UOTHER", "ts": "1000100.0", "text": "outra"}, {"user": botUser, "ts": "1000200.0", "text": "resposta"}}}, nil
		}
		return Event{"messages": []Event{{"user": "UOTHER", "ts": "1000299.0", "text": "Fala"}, {"user": "UOTHER", "ts": "1000300.0", "text": "Safe, valeu"}}}, nil
	}
	e := Event{"kind": "bot_dm", "user": "UOTHER", "channel": "DOTHER", "ts": "1000300.0", "thread_ts": "1000299.0"}
	rows, err := slackHistory(context.Background(), api, e, "")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range rows {
		got = append(got, m.Str("author")+":"+m.Str("text"))
	}
	if strings.Join(got, "|") != "você:O serviço precisa subir a versão|:outra|você:resposta|:Fala" {
		t.Fatal(got)
	}
	fail = true
	rows, err = slackHistory(context.Background(), api, e, "")
	if err != nil || len(rows) != 2 || !rows[0].Has("note") {
		t.Fatal(rows, err)
	}
}

// Someone who mentions the bot in a channel never gets the bot's DMs.
func TestSlackGuestMentionStaysInThread(t *testing.T) {
	api := func(ctx context.Context, who, method string, p map[string]any) (Event, error) {
		if method != "conversations.replies" {
			t.Fatal(method)
		}
		return Event{"messages": []Event{{"user": botUser, "ts": "1.0", "text": "aviso"}, {"user": "UOTHER", "ts": "2.0"}}}, nil
	}
	rows, err := slackHistory(context.Background(), api, Event{"kind": "bot_mention", "user": "UOTHER", "channel": "C1", "ts": "2.0", "thread_ts": "1.0"}, "")
	if err != nil || len(rows) != 1 || rows[0].Str("author") != "você" {
		t.Fatal(rows, err)
	}
}
