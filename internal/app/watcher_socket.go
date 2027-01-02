package app

import (
	"context"
	"net/url"
	"strings"
	"time"

	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/slack"

	"github.com/gorilla/websocket"
)

// Slack closes connections routinely. Buttons only work while one is open, so
// reconnect at once and slow down only when it keeps failing.
const socketRetry = time.Second

func (w *slackWatcher) sockets(ctx context.Context, failures chan<- error) {
	if event.Team == "" || event.AppID == "" {
		return
	}
	started := time.Now().Add(-30 * time.Second)
	floor := max(slack.Time(w.baseline), float64(started.Unix()))
	wait := socketRetry
	for ctx.Err() == nil {
		r, err := w.api(ctx, "app_token", "apps.connections.open", nil)
		if err == nil {
			u, err := url.Parse(r.Str("url"))
			if err == nil && u.Scheme == "wss" && u.User == nil && (strings.HasSuffix(u.Hostname(), ".slack.com") || strings.HasSuffix(u.Hostname(), ".slack-msgs.com")) {
				ws, resp, err := websocket.DefaultDialer.DialContext(ctx, u.String(), nil)
				if resp != nil && resp.Body != nil {
					resp.Body.Close()
				}
				if err == nil {
					w.connected.Store(true)
					opened := time.Now()
					err = w.socketLoop(ctx, ws, floor)
					w.connected.Store(false)
					if time.Since(opened) > time.Minute {
						wait = socketRetry
					}
					if err != nil {
						failures <- err
						return
					}
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(2*wait, time.Minute)
	}
}
func (w *slackWatcher) socketLoop(ctx context.Context, ws *websocket.Conn, floor float64) error {
	defer ws.Close()
	stop := context.AfterFunc(ctx, func() { _ = ws.Close() })
	defer stop()
	ws.SetReadLimit(16 << 20)
	reset := func() { _ = ws.SetReadDeadline(time.Now().Add(100 * time.Second)) }
	var socketApp string
	ping := ws.PingHandler()
	ws.SetPingHandler(func(data string) error { reset(); return ping(data) })
	for ctx.Err() == nil {
		reset()
		var envelope Event
		if err := ws.ReadJSON(&envelope); err != nil || envelope.Str("type") == "disconnect" {
			return nil
		}
		if envelope.Str("type") == "hello" {
			// Bound to this authenticated connection only. Reconnects must get a fresh hello.
			socketApp = base.Map(envelope["connection_info"]).Str("app_id")
			if socketApp != "" && socketApp != event.AppID {
				return nil
			}
			continue
		}
		if envelope.Str("envelope_id") == "" {
			continue
		}
		if envelope.Str("type") == "interactive" {
			payload := base.Map(envelope["payload"])
			if payload.Str("type") == "message_action" {
				w.messageShortcut(ctx, payload, socketApp)
			} else if decisionButton(payload) {
				w.decide(ctx, payload)
			} else if w.agentAction(ctx, payload) { /* already handled */
			} else if e := menuClick(ctx, w.db, payload); e != nil {
				if err := w.emit(e); err != nil {
					return err
				}
			} else if ok, link := parallelClick(ctx, w.db, payload); ok {
				go dismissQuestion(ctx, link)
			}
		}
		if envelope.Str("type") == "events_api" {
			w.agentEvent(ctx, base.Map(envelope["payload"]))
			e := watchSocketEvent(base.Map(envelope["payload"]))
			if e != nil && slack.Time(e["ts"]) >= floor {
				if err := w.emit(e); err != nil {
					return err
				}
			}
		}
		_ = ws.SetWriteDeadline(time.Now().Add(2500 * time.Millisecond))
		if err := ws.WriteJSON(Event{"envelope_id": envelope.Str("envelope_id")}); err != nil {
			return nil
		}
	}
	return nil
}
