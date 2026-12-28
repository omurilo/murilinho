package main

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestReviewNoticeOwnerOnly(t *testing.T) {
	post := SlackPost{Channel: "COTHER", Thread: "1.2", Text: "aviso"}
	for name, c := range map[string]struct {
		channel, refusal, sentTo string
		ephemeral, limited       bool
	}{
		"bot DM stays a normal message":      {channel: botDM, sentTo: botDM},
		"shared thread is owner only":        {channel: "COTHER", ephemeral: true},
		"refusal falls back to the bot DM":   {channel: "COTHER", refusal: "user_not_in_channel", ephemeral: true, sentTo: botDM},
		"rate limit keeps the notice queued": {channel: "COTHER", refusal: "ratelimited", ephemeral: true, limited: true},
	} {
		var asked Event
		var sent []SlackPost
		call := func(_ context.Context, method string, p map[string]any) (Event, error) {
			if method != "chat.postEphemeral" {
				t.Fatal(name, method)
			}
			asked = p
			if c.refusal != "" {
				return nil, &slackProblem{Code: c.refusal}
			}
			return Event{"ok": true}, nil
		}
		send := func(_ context.Context, p SlackPost) (Receipt, error) {
			sent = append(sent, p)
			return Receipt{OK: true, TS: "9.9"}, nil
		}
		p := post
		p.Channel = c.channel
		got, err := reviewNotice(context.Background(), call, send, Event{"mirror_thread_ts": "7.7"}, p)
		if err != nil || (asked != nil) != c.ephemeral || got.RateLimited != c.limited || got.OK == c.limited {
			t.Fatal(name, got, err, asked)
		}
		if c.ephemeral && (asked.str("user") != owner || asked.str("channel") != "COTHER" || asked.str("thread_ts") != "1.2") {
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
	got, err := reviewNotice(context.Background(), fail, func(context.Context, SlackPost) (Receipt, error) {
		t.Fatal("sent")
		return Receipt{}, nil
	}, Event{}, post)
	if err == nil || got.OK {
		t.Fatal(got, err)
	}
}
