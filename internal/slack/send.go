package slack

import (
	"context"
	"crypto/sha1"
	"errors"
	"fmt"
	"strings"
	"time"

	"murilinho/internal/base"
)

type Post struct {
	Job      int64   `json:"-"` // the request it answers
	Channel  string  `json:"channel"`
	Thread   string  `json:"thread_ts,omitempty"`
	Text     string  `json:"text"`
	Blocks   []Event `json:"blocks"`
	ClientID string  `json:"client_msg_id"`
	Unfurl   bool    `json:"unfurl_links"`
	Plain    []Event `json:"-"` // simpler blocks, used only if Slack rejects the first ones
}
type Receipt struct {
	OK          bool
	TS          string
	RateLimited bool
	RetryAfter  time.Duration
}
type Sender func(context.Context, Post) (Receipt, error)

// Same UUIDv5 URL namespace as the existing Slack sender. This is a message
// identifier, never evidence that Slack accepted an interrupted request.
func MessageID(key string) string {
	ns := []byte{0x6b, 0xa7, 0xb8, 0x11, 0x9d, 0xad, 0x11, 0xd1, 0x80, 0xb4, 0x00, 0xc0, 0x4f, 0xd4, 0x30, 0xc8}
	id := sha1.Sum(append(ns, []byte(key)...))
	id[6] = id[6]&15 | 80
	id[8] = id[8]&63 | 128
	return fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:16])
}

func (s Client) Send(ctx context.Context, p Post) (Receipt, error) {
	return Send(ctx, s.Do, p)
}
func Send(ctx context.Context, api Request, p Post) (Receipt, error) {
	params := Event{"channel": p.Channel, "text": p.Text, "unfurl_links": p.Unfurl, "client_msg_id": p.ClientID}
	if len(p.Blocks) != 0 {
		params["blocks"] = p.Blocks
	}
	if p.Thread != "" {
		params["thread_ts"] = p.Thread
	}
	r, err := api(ctx, "bot_token", "chat.postMessage", params)
	var problem *Problem
	// A layout refusal means nothing was posted, so an approval is never lost to it.
	if len(p.Plain) != 0 && errors.As(err, &problem) && base.In(problem.Code, "invalid_blocks", "invalid_blocks_format") {
		params["blocks"] = p.Plain
		r, err = api(ctx, "bot_token", "chat.postMessage", params)
	}
	if len(p.Plain) != 0 && errors.As(err, &problem) && base.In(problem.Code, "invalid_blocks", "invalid_blocks_format") {
		// Last resort: no buttons, but the text says how to answer. Escaped,
		// because outside a block a command could mention people.
		delete(params, "blocks")
		params["text"], params["mrkdwn"] = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(p.Text), false
		r, err = api(ctx, "bot_token", "chat.postMessage", params)
	}
	if errors.As(err, &problem) && problem.Code == "ratelimited" {
		return Receipt{RateLimited: true, RetryAfter: problem.Delay}, nil
	}
	if err != nil {
		return Receipt{}, err
	}
	return Receipt{OK: r["ok"] == true, TS: r.Str("ts")}, nil
}
