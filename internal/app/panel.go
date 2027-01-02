package app

import (
	"context"
	"database/sql"
	"path/filepath"

	"murilinho/internal/attachment"
	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/history"
	"murilinho/internal/panel"
	"murilinho/internal/room"
	"murilinho/internal/slack"
	"murilinho/internal/store"
)

// panelProgram connects the panel to this program.
func panelProgram(root string) panel.Program {
	return panel.Program{
		Queue: queueLocal,
		Status: func(tx *sql.Tx) (panel.Summary, error) {
			s, err := status(tx)
			return panel.Summary{Motor: s.Motor, Workers: s.Workers, Counts: s.Counts}, err
		},
		Update: updateCommand,
		History: func(ctx context.Context, e Event) ([]Event, error) {
			return history.Load(ctx, slack.Client{Root: root}, e, "")
		},
		PullWatch: func(link string) string {
			if m := watchPR.FindStringSubmatch("acompanhar pr " + link); m != nil {
				return m[1]
			}
			return ""
		},
		TalkWatch: func(link string, whole bool) (string, string) {
			return watchTarget(Event{}, map[bool]string{true: "dm", false: "thread"}[whole], link)
		},
		Follow: registerConversation,
	}
}

// queueLocal receives what the owner wrote in the panel. It follows the same
// path as a message of Slack.
func queueLocal(tx *sql.Tx, e Event) error {
	motor := store.Conf(tx, "motor", "codex")
	next, err := accept(tx, e, base.JSON(e), motor, store.Now())
	if err != nil || next == motor {
		return err
	}
	_, err = tx.Exec("INSERT OR REPLACE INTO config(key,value) VALUES('motor',?)", next)
	return err
}

// openRoom opens the conversation of the panel and answers, in this process,
// the calls about it.
func (r Runtime) openRoom() (*room.Room, func()) {
	reads, err := store.OpenReadOnly(filepath.Join(r.Root, "engine.sqlite3"))
	if err != nil {
		reads = r.DB
	}
	talk := room.New(r.DB, reads)
	talk.Dir = attachment.Uploads(r.Root)
	slack.Local = func(_, channel string) slack.Request {
		if channel == event.Room {
			return talk.API
		}
		return nil
	}
	return talk, func() {
		if reads != r.DB {
			reads.Close()
		}
	}
}

// roomClick runs a button of the conversation as the ones of Slack.
// It waits for the result, so the page shows the decision when it returns.
func (r Runtime) roomClick(ctx context.Context, payload Event) error {
	w := &slackApp{root: r.Root, db: r.DB, api: (slack.Client{Root: r.Root}).Do}
	defer w.Wait()
	return w.Interactive(ctx, payload, event.AppID, func(e Event) error {
		return store.Tx(r.DB, func(tx *sql.Tx) error { return queueLocal(tx, e) })
	})
}
