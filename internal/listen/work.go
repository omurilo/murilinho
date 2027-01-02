package listen

import (
	"context"
	"errors"
	"time"

	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/slack"
)

func (w *Watcher) work(ctx context.Context, deep bool) error {
	if w.DB == nil {
		return nil
	}
	if err := event.RefreshWork(w.DB); err != nil {
		return err
	}
	ch := event.WorkChannel()
	if ch == "" {
		delete(w.state, "work")
		return nil
	}
	st := base.Map(w.state["work"])
	if st == nil || st.Str("id") != ch || base.Map(st["threads"]) == nil {
		// Messages sent before the owner chose the channel are not requests.
		now := slack.Stamp(time.Now())
		st = Event{"id": ch, "last": now, "since": now, "threads": Event{}}
		w.state["work"] = st
	}
	last := st.Str("last")
	rows, err := w.messages(ctx, "bot_token", ch, "", last)
	if err == nil {
		for _, m := range rows {
			if err := w.Emit(watchEvent(m, ch, "", "request")); err != nil {
				return err
			}
			st["last"] = m.Str("ts")
		}
		err = w.replies(ctx, ch, deep, st.Str("since"), base.Map(st["threads"]))
	}
	if err == nil && (deep || st["counted"] != true) {
		st["counted"] = true
		if err = w.audience(ctx, ch); err != nil {
			return err
		}
	}
	state := "ok"
	if err != nil {
		var problem *slack.Problem
		if !errors.As(err, &problem) || problem.Delay > 0 {
			return err
		}
		state = problem.Code
	}
	_, err = w.DB.Exec("INSERT INTO config VALUES('work_channel_state',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value WHERE value!=excluded.value", state)
	return err
}

// audience is informative. A missing scope leaves the count unknown.
func (w *Watcher) audience(ctx context.Context, ch string) error {
	others, p := 0, Event{"channel": ch, "limit": 200}
	for page := 0; page < 10; page++ {
		r, err := w.API(ctx, "bot_token", "conversations.members", p)
		if err != nil {
			return watchTransient(err)
		}
		for _, u := range base.Strings(r["members"]) {
			if u != event.Owner && u != event.BotUser {
				others++
			}
		}
		next := slack.Next(r)
		if next == "" || next == p.Str("cursor") {
			break
		}
		p["cursor"] = next
	}
	_, err := w.DB.Exec("INSERT INTO config VALUES('work_channel_others',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value WHERE value!=excluded.value", others)
	return err
}
