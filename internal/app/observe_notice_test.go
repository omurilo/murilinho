package app

import (
	"context"
	"errors"
	"strings"
	"testing"

	"murilinho/internal/event"
	"murilinho/internal/slack"
)

func TestReviewNoticeOwnerOnly(t *testing.T) {
	post := slack.Post{Channel: "COTHER", Thread: "1.2", Text: "aviso"}
	for name, c := range map[string]struct {
		channel, refusal, sentTo string
		ephemeral, limited       bool
	}{
		"bot DM stays a normal message":      {channel: event.BotDM, sentTo: event.BotDM},
		"shared thread is owner only":        {channel: "COTHER", ephemeral: true},
		"refusal falls back to the bot DM":   {channel: "COTHER", refusal: "user_not_in_channel", ephemeral: true, sentTo: event.BotDM},
		"rate limit keeps the notice queued": {channel: "COTHER", refusal: "ratelimited", ephemeral: true, limited: true},
	} {
		var asked Event
		var sent []slack.Post
		call := func(_ context.Context, method string, p map[string]any) (Event, error) {
			if method != "chat.postEphemeral" {
				t.Fatal(name, method)
			}
			asked = p
			if c.refusal != "" {
				return nil, &slack.Problem{Code: c.refusal}
			}
			return Event{"ok": true}, nil
		}
		send := func(_ context.Context, p slack.Post) (slack.Receipt, error) {
			sent = append(sent, p)
			return slack.Receipt{OK: true, TS: "9.9"}, nil
		}
		p := post
		p.Channel = c.channel
		got, err := reviewNotice(context.Background(), call, send, Event{"mirror_thread_ts": "7.7"}, p)
		if err != nil || (asked != nil) != c.ephemeral || got.RateLimited != c.limited || got.OK == c.limited {
			t.Fatal(name, got, err, asked)
		}
		if c.ephemeral && (asked.Str("user") != event.Owner || asked.Str("channel") != "COTHER" || asked.Str("thread_ts") != "1.2") {
			t.Fatal(name, asked)
		}
		if c.sentTo == "" {
			if len(sent) != 0 {
				t.Fatal(name, sent)
			}
			continue
		}
		if len(sent) != 1 || sent[0].Channel != c.sentTo {
			t.Fatal(name, sent)
		}
		if c.refusal != "" && (sent[0].Thread != "7.7" || !strings.Contains(sent[0].Text, "<#COTHER>")) {
			t.Fatal(name, sent[0])
		}
	}
	// A failure Slack did not answer leaves the outcome uncertain: no second copy.
	fail := func(context.Context, string, map[string]any) (Event, error) { return nil, errors.New("timeout") }
	got, err := reviewNotice(context.Background(), fail, func(context.Context, slack.Post) (slack.Receipt, error) {
		t.Fatal("sent")
		return slack.Receipt{}, nil
	}, Event{}, post)
	if err == nil || got.OK {
		t.Fatal(got, err)
	}
}
