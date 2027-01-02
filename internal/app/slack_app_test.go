package app

import (
	"testing"

	"murilinho/internal/event"
	"murilinho/internal/listen"
)

// What is open on the screen goes only with a message of the owner, in the DM
// with the bot, that talks about it.
func TestScreenOnlyWhenAsked(t *testing.T) {
	prevTeam, prevApp := event.Team, event.AppID
	event.Team, event.AppID = "TTEST", "ATEST"
	defer func() { event.Team, event.AppID = prevTeam, prevApp }()
	for name, c := range map[string]struct {
		user, channel, text string
		want                bool
	}{
		"pergunta sobre a tela":   {event.Owner, event.BotDM, "resume essa thread", true},
		"acompanhar o aberto":     {event.Owner, event.BotDM, "acompanhar thread", true},
		"outro assunto":           {event.Owner, event.BotDM, "fila status", false},
		"outra pessoa na DM dela": {"UANA0001", "DANA0001", "resume essa thread", false},
	} {
		m := Event{"type": "message", "channel_type": "im", "channel": c.channel, "user": c.user, "ts": "1700000000.000001", "text": c.text,
			"app_context": Event{"entities": []Event{{"type": "slack#/types/channel_id", "value": "CGERAL01"}}}}
		e := listen.SocketEvent(Event{"team_id": "TTEST", "api_app_id": "ATEST", "event": m}, (&slackApp{}).Enrich)
		if e == nil || e.Has("_screen") != c.want {
			t.Error(name, e)
		}
	}
}
