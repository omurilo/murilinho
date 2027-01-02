package event

import "testing"

func TestIdentity(t *testing.T) {
	old := Identity{Owner: Owner, Bot: BotUser, DM: BotDM, Self: SelfDM, Team: Team, App: AppID, Name: BotName}
	mention := Mention
	t.Cleanup(func() {
		Owner, BotUser, BotDM, SelfDM, Team, AppID, BotName, Mention = old.Owner, old.Bot, old.DM, old.Self, old.Team, old.App, old.Name, mention
	})
	ok := Identity{Owner: "UANA0001", Bot: "UBOT0001", DM: "DANA0001", Self: "DSELF001", Team: "TLOJA001"}
	for name, change := range map[string]func(*Identity){
		"sem dono":       func(i *Identity) { i.Owner = "" },
		"dono é o bot":   func(i *Identity) { i.Owner = i.Bot },
		"DM é um canal":  func(i *Identity) { i.DM = "CGERAL01" },
		"id malformado":  func(i *Identity) { i.Team = "t-1" },
		"sem id do time": func(i *Identity) { i.Team = "" },
	} {
		bad := ok
		if change(&bad); bad.Install() == nil {
			t.Error("accepted:", name)
		}
	}
	if Owner != old.Owner {
		t.Fatal("a refused identity was installed")
	}
	if err := ok.Install(); err != nil || Owner != "UANA0001" || !Mention.MatchString("oi <@UBOT0001|bot>") || Mention.MatchString("<@UANA0001>") {
		t.Fatal(err)
	}
}

// Being in the work channel gives no authority: only the author does.
func TestWhoAndWhere(t *testing.T) {
	old := WorkChannel()
	SetWorkChannel("CTRABALHO")
	t.Cleanup(func() { SetWorkChannel(old) })
	for _, c := range []struct {
		name                  string
		e                     Event
		owner, present        bool
		channel, thread       string
		approval, approvalThr string
	}{
		{"dono na DM", Event{"kind": "request", "user": Owner, "channel": BotDM, "ts": "1"}, true, false, BotDM, "1", BotDM, "1"},
		{"dono no canal de trabalho", Event{"kind": "request", "user": Owner, "channel": "CTRABALHO", "ts": "2", "thread_ts": "1"}, true, false, "CTRABALHO", "1", "CTRABALHO", "1"},
		{"dono em outro canal", Event{"kind": "request", "user": Owner, "channel": "CGERAL01", "ts": "2"}, true, false, "CGERAL01", "2", "CTRABALHO", ""},
		{"dono no painel", Event{"kind": "request", "user": Owner, "channel": Room, "ts": "2", "thread_ts": "1"}, true, false, Room, "1", Room, "1"},
		{"outra pessoa no canal de trabalho", Event{"kind": "request", "user": "UANA0001", "channel": "CTRABALHO", "ts": "2"}, false, false, "CTRABALHO", "2", "CTRABALHO", "2"},
		{"robô com o id do dono", Event{"kind": "request", "user": Owner, "channel": BotDM, "ts": "1", "bot_id": "B1"}, false, false, BotDM, "1", BotDM, "1"},
		{"outra pessoa, com o dono na conversa", Event{"kind": "bot_mention", "user": "UANA0001", "channel": "DANA0001", "ts": "3", "_owner_dm": true}, false, true, "UANA0001", "", "CTRABALHO", ""},
		{"mensagem pessoal", Event{"kind": "incoming", "user": "UANA0001", "channel": "DANA0001", "ts": "3", "mirror_thread_ts": "9"}, false, false, BotDM, "9", "CTRABALHO", ""},
		{"thread só no link", Event{"kind": "request", "user": Owner, "channel": "CGERAL01", "ts": "5", "permalink": "https://x.slack.com/a?thread_ts=4"}, true, false, "CGERAL01", "4", "CTRABALHO", ""},
	} {
		if FromOwner(c.e) != c.owner || OwnerPresent(c.e) != c.present {
			t.Error(c.name, "author")
		}
		if ch, th := Destination(c.e); ch != c.channel || th != c.thread {
			t.Error(c.name, "answer", ch, th)
		}
		if ch, th := ApprovalPlace(c.e); ch != c.approval || th != c.approvalThr {
			t.Error(c.name, "approval", ch, th)
		}
	}
}
