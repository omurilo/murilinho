package app

import (
	"context"
	"errors"
	"testing"

	"murilinho/internal/access"
	"murilinho/internal/event"
	"murilinho/internal/history"
	"murilinho/internal/listen"
)

func ownerDMMention(user string) Event {
	return Event{"kind": "bot_mention", "user": user, "channel": "DPERSONAL", "ts": "40.1", "text": "<@" + event.BotUser + "> o init quebrou", "_owner_dm": true, "_personal_dm": true}
}

func TestOwnerDMMentionActs(t *testing.T) {
	e := ownerDMMention("UOTHER")
	if !event.OwnerPresent(e) || !event.OwnerDM(e) {
		t.Fatal("menção na DM do dono deveria valer como presença do dono", e)
	}
	if got, why := eventDecision(e); got != "ai" {
		t.Fatal(got, why)
	}
	if ch, thread := event.Destination(e); ch != "UOTHER" || thread != "" {
		t.Fatal("o bot não está na DM entre duas pessoas; responde na DM dele com a pessoa", ch, thread)
	}
}

func TestOwnerDMMentionNeedsTheFlag(t *testing.T) {
	e := ownerDMMention("UOTHER")
	delete(e, "_owner_dm")
	if event.OwnerPresent(e) {
		t.Fatal(e)
	}
	if got, _ := eventDecision(e); got != "ignore" {
		t.Fatal("menção em DM sem a presença do dono confirmada segue ignorada", got)
	}
	for _, user := range []string{event.Owner, event.BotUser, "nobody"} {
		if event.OwnerPresent(ownerDMMention(user)) {
			t.Fatal("só uma pessoa de fora conta como presença do dono", user)
		}
	}
	bot := ownerDMMention("UOTHER")
	bot["bot_id"] = "B1"
	if event.OwnerPresent(bot) {
		t.Fatal("mensagem automática não conta", bot)
	}
}

func TestGroupDMMentionByOtherIsGuest(t *testing.T) {
	msg := Event{"user": "UOTHER", "text": "<@" + event.BotUser + "> me ajuda", "ts": "41.1"}
	e := listen.Mention(msg, "GGROUP", true)
	if e == nil || e.Str("kind") != "bot_mention" || e["_personal_dm"] != true {
		t.Fatal("menção ao bot em grupo deveria chegar como bot_mention", e)
	}
	if event.OwnerPresent(e) || !access.Guest(e) {
		t.Fatal("sem confirmar o dono no grupo, a pessoa segue como convidada", e)
	}
	if got, why := eventDecision(e); got != "ai" {
		t.Fatal(got, why)
	}
	if ch, _ := event.Destination(e); ch != "GGROUP" {
		t.Fatal(ch)
	}
	if listen.Mention(msg, "DTHIRD", false) != nil {
		t.Fatal("DM 1:1 não chega por app_mention")
	}
}

func TestSlackGroupDMThread(t *testing.T) {
	msg := Event{"user": event.Owner, "text": "<@" + event.BotUser + "> contexto", "ts": "31.1", "thread_ts": "2.0"}
	e := listen.Mention(msg, "GGROUP", true)
	if !event.Personal(e) {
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
			return Event{"members": []any{event.Owner}}, nil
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
	rows, err := history.Around(context.Background(), api, e, "")
	if err != nil || len(rows) != 1 || calls != 5 || !e.Has("_dm_context_next") {
		t.Fatal(err, calls, e)
	}
}
