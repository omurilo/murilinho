// Package slack talks to the Slack API with the credentials of the profile:
// calls, messages, files and the app itself. What a message means is decided by
// who uses it.
package slack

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

	"murilinho/internal/base"
)

// Event is an object of the API.
type Event = base.Object

type Client struct{ Root string }
type Request func(context.Context, string, string, map[string]any) (Event, error)
type Problem struct {
	Code  string
	Delay time.Duration
}

func (p *Problem) Error() string { return "slack:" + p.Code }

// ErrOffline means no connection was ever obtained, so Slack received
// nothing and the same request may be repeated.
var ErrOffline = errors.New("slack:offline")

// Unanswered reports a failure that is not a decision by Slack. Unless it
// is ErrOffline, the request may still have taken effect.
func Unanswered(err error) bool {
	if err == nil {
		return false
	}
	var p *Problem
	if errors.As(err, &p) {
		return base.In(p.Code, "ratelimited", "internal_error", "fatal_error", "request_timeout", "service_unavailable")
	}
	return errors.Is(err, ErrOffline) || base.In(err.Error(), "slack:network", "slack:http_error", "slack:invalid_response")
}

// Retry is the wait, in seconds, before repeating an unanswered request.
func Retry(err error) float64 {
	var p *Problem
	if errors.As(err, &p) && p.Delay > 0 {
		return p.Delay.Seconds()
	}
	return 15
}

var methodName = regexp.MustCompile("^[a-zA-Z][a-zA-Z0-9.]+$")
var errorCode = regexp.MustCompile("^[a-z0-9_]{1,80}$")
var HTTP = &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func Next(e Event) string      { return base.Map(e["response_metadata"]).Str("next_cursor") }
func Stamp(t time.Time) string { return fmt.Sprintf("%d.%06d", t.Unix(), t.Nanosecond()/1000) }
func Time(v any) float64 {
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

// Local answers the calls about a conversation that does not exist in Slack, or
// returns nil when the channel is a real one. Nothing of it leaves this machine.
var Local func(root, channel string) Request

func (s Client) Do(ctx context.Context, identity, method string, params map[string]any) (Event, error) {
	if !methodName.MatchString(method) {
		return nil, errors.New("slack:invalid_method")
	}
	if Local != nil {
		for _, key := range []string{"channel", "channel_id"} {
			if ch, ok := params[key].(string); ok {
				if call := Local(s.Root, ch); call != nil {
					return call(ctx, identity, method, params)
				}
			}
		}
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
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, API+method, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, errors.New("slack:request")
	}
	if method == "slackLists.items.list" {
		raw, err := json.Marshal(params)
		if err != nil {
			return nil, errors.New("slack:invalid_parameter")
		}
		req, err = http.NewRequestWithContext(ctx, "POST", API+method, bytes.NewReader(raw))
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
	resp, err := HTTP.Do(req)
	if err != nil {
		if !connected.Load() {
			return nil, ErrOffline
		}
		return nil, errors.New("slack:network")
	}
	defer resp.Body.Close()
	return decode(resp)
}
func decode(resp *http.Response) (Event, error) {
	if resp.StatusCode == http.StatusTooManyRequests {
		seconds, err := strconv.Atoi(resp.Header.Get("Retry-After"))
		if err != nil || seconds < 1 {
			seconds = 30
		}
		return Event{"ok": false, "error": "ratelimited"}, &Problem{"ratelimited", time.Duration(seconds) * time.Second}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("slack:http_error")
	}
	var v Event
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&v); err != nil {
		return nil, errors.New("slack:invalid_response")
	}
	if v["ok"] != true {
		code := v.Str("error")
		if !errorCode.MatchString(code) {
			code = "api_error"
		}
		problem := &Problem{Code: code}
		if code == "ratelimited" {
			problem.Delay = 30 * time.Second
		}
		return v, problem
	}
	return v, nil
}
func (s Client) Call(ctx context.Context, method string, params map[string]any) (Event, error) {
	return s.Do(ctx, "bot_token", method, params)
}
func (s Client) UserRead(ctx context.Context, method string, params map[string]any) (Event, error) {
	return s.Do(ctx, "token", method, params)
}

// DiscoverSelf avoids opening a DM or changing the user's Slack state.
func (s Client) DiscoverSelf(ctx context.Context, uid string) (string, error) {
	if uid == "" {
		return "", errors.New("slack:invalid_user")
	}
	p := Event{"types": "im", "limit": 200, "exclude_archived": true}
	for i := 0; i < 20; i++ {
		reply, err := s.UserRead(ctx, "conversations.list", p)
		if err != nil {
			return "", err
		}
		for _, c := range base.Items(reply["channels"]) {
			if c["is_im"] == true && c.Str("user") == uid && strings.HasPrefix(c.Str("id"), "D") {
				return c.Str("id"), nil
			}
		}
		next := Next(reply)
		if next == "" || next == p.Str("cursor") {
			break
		}
		p["cursor"] = next
	}
	return "", errors.New("slack:self_dm_not_found")
}
