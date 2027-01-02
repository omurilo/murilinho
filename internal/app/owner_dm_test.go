package app

import (
	"testing"

	"murilinho/internal/access"
	"murilinho/internal/event"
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
	e := watchMention(msg, "GGROUP", true)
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
	if watchMention(msg, "DTHIRD", false) != nil {
		t.Fatal("DM 1:1 não chega por app_mention")
	}
}
