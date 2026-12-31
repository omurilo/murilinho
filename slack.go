package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

type Slack struct{ Root string }
type slackRequest func(context.Context, string, string, map[string]any) (Event, error)
type slackProblem struct {
	Code  string
	Delay time.Duration
}

func (p *slackProblem) Error() string { return "slack:" + p.Code }

// errSlackOffline means no connection was ever obtained, so Slack received
// nothing and the same request may be repeated.
var errSlackOffline = errors.New("slack:offline")

// slackUnanswered reports a failure that is not a decision by Slack. Unless it
// is errSlackOffline, the request may still have taken effect.
func slackUnanswered(err error) bool {
	if err == nil {
		return false
	}
	var p *slackProblem
	if errors.As(err, &p) {
		return panelIn(p.Code, "ratelimited", "internal_error", "fatal_error", "request_timeout", "service_unavailable")
	}
	return errors.Is(err, errSlackOffline) || panelIn(err.Error(), "slack:network", "slack:http_error", "slack:invalid_response")
}

// slackRetry is the wait, in seconds, before repeating an unanswered request.
func slackRetry(err error) float64 {
	var p *slackProblem
	if errors.As(err, &p) && p.Delay > 0 {
		return p.Delay.Seconds()
	}
	return 15
}

var slackMethod = regexp.MustCompile("^[a-zA-Z][a-zA-Z0-9.]+$")
var slackCode = regexp.MustCompile("^[a-z0-9_]{1,80}$")
var slackHTTP = &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func slackMap(v any) Event {
	switch x := v.(type) {
	case Event:
		return x
	case map[string]any:
		return Event(x)
	}
	return nil
}
func slackItems(v any) []Event {
	if items, ok := v.([]Event); ok {
		return items
	}
	rows, _ := v.([]any)
	out := make([]Event, 0, len(rows))
	for _, item := range rows {
		if e := slackMap(item); e != nil {
			out = append(out, e)
		}
	}
	return out
}
func slackNext(e Event) string      { return slackMap(e["response_metadata"]).str("next_cursor") }
func slackStamp(t time.Time) string { return fmt.Sprintf("%d.%06d", t.Unix(), t.Nanosecond()/1000) }
func slackTime(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case string:
		f, _ := strconv.ParseFloat(x, 64)
		return f
	}
	return 0
}
func slackClip(t string, n int) string {
	r := []rune(t)
	if len(r) > n {
		return string(r[:n])
	}
	return t
}
func slackCopy(e Event, keys ...string) Event {
	m := Event{}
	for _, k := range keys {
		if v, ok := e[k]; ok {
			m[k] = v
		}
	}
	return m
}

func (s Slack) request(ctx context.Context, identity, method string, params map[string]any) (Event, error) {
	if !slackMethod.MatchString(method) {
		return nil, errors.New("slack:invalid_method")
	}
	switch identity {
	case "app_token":
		if method != "apps.connections.open" {
			return nil, errors.New("slack:invalid_scope")
		}
	case "token":
		switch method {
		case "auth.test", "conversations.info", "conversations.history", "conversations.replies", "conversations.members", "conversations.list", "search.messages", "users.info":
		default:
			return nil, errors.New("slack:read_only")
		}
	case "token_send":
		// Reserved for messages approved by the controller. See message.go.
		switch method {
		case "chat.postMessage", "chat.update", "conversations.open":
		default:
			return nil, errors.New("slack:invalid_scope")
		}
		identity = "token"
	case "bot_token":
	default:
		return nil, errors.New("slack:invalid_identity")
	}
	path := filepath.Join(s.Root, identity)
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0077 != 0 {
		return nil, errors.New("slack:credential_unavailable")
	}
	data, err := os.ReadFile(path)
	if err != nil || len(bytes.TrimSpace(data)) == 0 {
		return nil, errors.New("slack:credential_unavailable")
	}
	defer clear(data)
	form := url.Values{}
	for k, v := range params {
		if k == "token" {
			return nil, errors.New("slack:invalid_parameter")
		}
		switch x := v.(type) {
		case string:
			form.Set(k, x)
		case nil:
			continue
		default:
			b, err := json.Marshal(x)
			if err != nil {
				return nil, errors.New("slack:invalid_parameter")
			}
			form.Set(k, string(b))
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, slackAPI+method, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, errors.New("slack:request")
	}
	if method == "slackLists.items.list" {
		raw, err := json.Marshal(params)
		if err != nil {
			return nil, errors.New("slack:invalid_parameter")
		}
		req, err = http.NewRequestWithContext(ctx, "POST", slackAPI+method, bytes.NewReader(raw))
		if err != nil {
			return nil, errors.New("slack:request")
		}
		req.Header.Set("Content-Type", "application/json")
	} else {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	req.Header.Set("Authorization", "Bearer "+string(bytes.TrimSpace(data)))
	var connected atomic.Bool
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }}))
	resp, err := slackHTTP.Do(req)
	if err != nil {
		if !connected.Load() {
			return nil, errSlackOffline
		}
		return nil, errors.New("slack:network")
	}
	defer resp.Body.Close()
	return decodeSlack(resp)
}
func decodeSlack(resp *http.Response) (Event, error) {
	if resp.StatusCode == http.StatusTooManyRequests {
		seconds, err := strconv.Atoi(resp.Header.Get("Retry-After"))
		if err != nil || seconds < 1 {
			seconds = 30
		}
		return Event{"ok": false, "error": "ratelimited"}, &slackProblem{"ratelimited", time.Duration(seconds) * time.Second}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("slack:http_error")
	}
	var v Event
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&v); err != nil {
		return nil, errors.New("slack:invalid_response")
	}
	if v["ok"] != true {
		code := v.str("error")
		if !slackCode.MatchString(code) {
			code = "api_error"
		}
		problem := &slackProblem{Code: code}
		if code == "ratelimited" {
			problem.Delay = 30 * time.Second
		}
		return v, problem
	}
	return v, nil
}
func (s Slack) Call(ctx context.Context, method string, params map[string]any) (Event, error) {
	return s.request(ctx, "bot_token", method, params)
}
func (s Slack) UserRead(ctx context.Context, method string, params map[string]any) (Event, error) {
	return s.request(ctx, "token", method, params)
}

// DiscoverSelf avoids opening a DM or changing the user's Slack state.
func (s Slack) DiscoverSelf(ctx context.Context, uid string) (string, error) {
	if uid == "" {
		return "", errors.New("slack:invalid_user")
	}
	p := Event{"types": "im", "limit": 200, "exclude_archived": true}
	for i := 0; i < 20; i++ {
		reply, err := s.UserRead(ctx, "conversations.list", p)
		if err != nil {
			return "", err
		}
		for _, c := range slackItems(reply["channels"]) {
			if c["is_im"] == true && c.str("user") == uid && strings.HasPrefix(c.str("id"), "D") {
				return c.str("id"), nil
			}
		}
		next := slackNext(reply)
		if next == "" || next == p.str("cursor") {
			break
		}
		p["cursor"] = next
	}
	return "", errors.New("slack:self_dm_not_found")
}
func (s Slack) Send(ctx context.Context, p SlackPost) (Receipt, error) {
	return slackSend(ctx, s.request, p)
}
func slackSend(ctx context.Context, api slackRequest, p SlackPost) (Receipt, error) {
	params := Event{"channel": p.Channel, "text": p.Text, "unfurl_links": p.Unfurl, "client_msg_id": p.ClientID}
	if len(p.Blocks) != 0 {
		params["blocks"] = p.Blocks
	}
	if p.Thread != "" {
		params["thread_ts"] = p.Thread
	}
	r, err := api(ctx, "bot_token", "chat.postMessage", params)
	var problem *slackProblem
	// A layout refusal means nothing was posted, so an approval is never lost to it.
	if len(p.Plain) != 0 && errors.As(err, &problem) && panelIn(problem.Code, "invalid_blocks", "invalid_blocks_format") {
		params["blocks"] = p.Plain
		r, err = api(ctx, "bot_token", "chat.postMessage", params)
	}
	if len(p.Plain) != 0 && errors.As(err, &problem) && panelIn(problem.Code, "invalid_blocks", "invalid_blocks_format") {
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
	return Receipt{OK: r["ok"] == true, TS: r.str("ts")}, nil
}
func (s Slack) React(ctx context.Context, e Event, name string) error {
	return slackReaction(ctx, s.request, e, name)
}
func slackReaction(ctx context.Context, api slackRequest, e Event, name string) error {
	if e.str("channel") == selfDM {
		return nil
	}
	op := "reactions.add"
	if strings.HasPrefix(name, "-") {
		op = "reactions.remove"
		name = strings.TrimPrefix(name, "-")
	}
	r, err := api(ctx, "bot_token", op, Event{"channel": e.str("channel"), "timestamp": e.str("ts"), "name": name})
	if r.str("error") == "already_reacted" || r.str("error") == "no_reaction" {
		return nil
	}
	return err
}
