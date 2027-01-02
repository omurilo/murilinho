package app

import (
	"context"
	"database/sql"
	"strings"
	"sync"
	"sync/atomic"

	"murilinho/internal/history"
	"murilinho/internal/slack"
)

// slackApp reacts to what people do in Slack besides writing: buttons,
// shortcuts, menus and the home of the app.
type slackApp struct {
	root       string
	db         *sql.DB
	api        slack.Request
	emit       func(Event) error
	homeUntil  atomic.Int64
	publishing atomic.Bool
	clicks     sync.WaitGroup
}

func (w *slackApp) Decision(e Event) (string, string) { return eventDecision(e) }

func (w *slackApp) Enrich(e Event, raw any) {
	if !history.AboutScreen.MatchString(e.Str("text")) && !watchConversation.MatchString(strings.TrimSpace(e.Str("text"))) {
		return
	}
	if screen := screenContext(raw); len(screen) > 0 {
		e["_screen"] = screen
	}
}

func (w *slackApp) Interactive(ctx context.Context, payload Event, app string, emit func(Event) error) error {
	w.emit = emit
	if payload.Str("type") == "message_action" {
		w.messageShortcut(ctx, payload, app)
	} else if decisionButton(payload) {
		w.decide(ctx, payload)
	} else if w.agentAction(ctx, payload) { /* already handled */
	} else if e := menuClick(ctx, w.db, payload); e != nil {
		return emit(e)
	} else if ok, link := parallelClick(ctx, w.db, payload); ok {
		go dismissQuestion(ctx, link)
	}
	return nil
}

func (w *slackApp) AppEvent(ctx context.Context, payload Event) { w.agentEvent(ctx, payload) }
func (w *slackApp) Background(ctx context.Context)              { w.homeLoop(ctx) }
func (w *slackApp) Wait()                                       { w.clicks.Wait() }
