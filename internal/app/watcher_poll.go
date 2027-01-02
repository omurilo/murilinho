package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/slack"
)

// Never advance a watermark past an unread page, even when a response is newest-first.
func (w *slackWatcher) pages(ctx context.Context, identity, method, key string, p Event, limit int) ([]Event, error) {
	var rows []Event
	for i := 0; i < limit; i++ {
		r, err := w.api(ctx, identity, method, p)
		if err != nil {
			return nil, err
		}
		page := base.Items(r[key])
		rows = append(rows, page...)
		next := slack.Next(r)
		if next == "" {
			if !r.Has("has_more") || key != "messages" {
				return rows, nil
			}
			if len(page) == 0 {
				break
			}
			slackSort(page)
			if method == "conversations.replies" {
				latest := page[len(page)-1].Str("ts")
				if slack.Time(latest) <= slack.Time(p["oldest"]) {
					break
				}
				p["oldest"] = latest
			} else {
				earliest := page[0].Str("ts")
				if p.Has("latest") && slack.Time(earliest) >= slack.Time(p["latest"]) {
					break
				}
				p["latest"] = earliest
			}
			delete(p, "cursor")
			continue
		}
		if next == p.Str("cursor") {
			break
		}
		p["cursor"] = next
	}
	return nil, &slack.Problem{Code: "incomplete_history"}
}
func (w *slackWatcher) messages(ctx context.Context, identity, ch, thread, since string) ([]Event, error) {
	p := Event{"channel": ch, "oldest": since, "inclusive": false, "limit": 100}
	method := "conversations.history"
	if thread != "" {
		p["ts"] = thread
		method = "conversations.replies"
	}
	rows, err := w.pages(ctx, identity, method, "messages", p, 80)
	if err != nil {
		return nil, err
	}
	slackSort(rows)
	return slices.DeleteFunc(rows, func(m Event) bool { return m.Str("ts") == thread || slack.Time(m["ts"]) <= slack.Time(since) }), nil
}
func watchTransient(err error) error {
	var problem *slack.Problem
	if errors.As(err, &problem) && problem.Delay > 0 {
		return err
	}
	return nil
}
func (w *slackWatcher) direct(ctx context.Context, identity, ch string, last *string) error {
	if ch == "" {
		return nil
	}
	rows, err := w.messages(ctx, identity, ch, "", *last)
	if err != nil {
		return watchTransient(err)
	}
	for _, m := range rows {
		if err = w.emit(watchEvent(m, ch, "", "request")); err != nil {
			return err
		}
		*last = m.Str("ts")
	}
	return nil
}
func (w *slackWatcher) parents(ctx context.Context, ch string, deep bool) ([]Event, error) {
	p := Event{"channel": ch, "limit": 100}
	var rows []Event
	cutoff := float64(time.Now().Add(-48 * time.Hour).Unix())
	for page := 0; page < 10; page++ {
		r, err := w.api(ctx, "bot_token", "conversations.history", p)
		if err != nil {
			return nil, err
		}
		msgs := base.Items(r["messages"])
		rows = append(rows, msgs...)
		next := slack.Next(r)
		if !deep || len(msgs) == 0 || next == "" || next == p.Str("cursor") || slack.Time(msgs[len(msgs)-1]["ts"]) < cutoff {
			break
		}
		p["cursor"] = next
	}
	return rows, nil
}
func (w *slackWatcher) replies(ctx context.Context, ch string, deep bool, since string, bt Event) error {
	parents, err := w.parents(ctx, ch, deep)
	if err != nil {
		return err
	}
	cutoff := float64(time.Now().Add(-48 * time.Hour).Unix())
	for _, parent := range parents {
		ts := parent.Str("ts")
		latest := slack.Time(parent["latest_reply"])
		if latest < cutoff {
			continue
		}
		last := bt.Str(ts)
		if last == "" {
			last = since
			if slack.Time(ts) > slack.Time(last) {
				last = ts
			}
		}
		if latest <= slack.Time(last) {
			continue
		}
		msgs, err := w.messages(ctx, "bot_token", ch, ts, last)
		if err != nil {
			if watchTransient(err) != nil {
				return err
			}
			continue
		}
		for _, m := range msgs {
			if err = w.emit(watchEvent(m, ch, ts, "request")); err != nil {
				return err
			}
			bt[ts] = m.Str("ts")
		}
	}
	for ts, last := range bt {
		if slack.Time(ts) < cutoff && slack.Time(last) < cutoff {
			delete(bt, ts)
		}
	}
	return nil
}
func (w *slackWatcher) threads(ctx context.Context, deep bool) error {
	if err := watchTransient(w.replies(ctx, event.BotDM, deep, w.baseline, base.Map(w.state["bt"]))); err != nil {
		return err
	}
	cutoff := float64(time.Now().Add(-48 * time.Hour).Unix())
	mt := base.Map(w.state["mt"])
	var keys []string
	for k, v := range mt {
		if slack.Time(base.Map(v)["act"]) < cutoff {
			delete(mt, k)
			continue
		}
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		return slack.Time(base.Map(mt[keys[i]])["act"]) > slack.Time(base.Map(mt[keys[j]])["act"])
	})
	for _, key := range keys[:min(len(keys), 6)] {
		ch, ts, ok := strings.Cut(key, ":")
		if !ok {
			continue
		}
		item := base.Map(mt[key])
		msgs, err := w.messages(ctx, "token", ch, ts, item.Str("last"))
		if err != nil {
			if watchTransient(err) != nil {
				return err
			}
			continue
		}
		for _, m := range msgs {
			e := watchEvent(m, ch, ts, "request")
			if e != nil && !event.Mention.MatchString(m.Str("text")) {
				e["via"] = "bot_thread"
				if err = w.emit(e); err != nil {
					return err
				}
			}
			item["last"] = m.Str("ts")
			item["act"] = slack.Time(m["ts"])
		}
	}
	return nil
}
func (w *slackWatcher) search(ctx context.Context, target string) error {
	var seen []string
	switch data := w.state["mseen"].(type) {
	case []string:
		seen = data
	case []any:
		for _, x := range data {
			if v, ok := x.(string); ok {
				seen = append(seen, v)
			}
		}
	}
	mt := base.Map(w.state["mt"])
	var matches []Event
	for page := 1; page <= 20; page++ {
		r, err := w.api(ctx, "token", "search.messages", Event{"query": "<@" + target + ">", "sort": "timestamp", "sort_dir": "desc", "count": 50, "page": page})
		if err != nil {
			return watchTransient(err)
		}
		result := base.Map(r["messages"])
		items := base.Items(result["matches"])
		reached := false
		for _, m := range items {
			ch := base.Map(m["channel"]).Str("id")
			key := ch + ":" + m.Str("ts")
			if target == event.BotUser {
				key = "bot:" + key
			}
			if slices.Contains(seen, key) || slack.Time(m["ts"]) <= slack.Time(w.state["start"]) {
				reached = true
				continue
			}
			matches = append(matches, m)
		}
		if reached || len(items) < 50 || slack.Time(base.Map(result["paging"])["pages"]) <= float64(page) {
			break
		}
	}
	slackSort(matches)
	for _, m := range matches {
		c := base.Map(m["channel"])
		ch := c.Str("id")
		personal := c.Has("is_im") || c.Has("is_mpim")
		key := ch + ":" + m.Str("ts")
		var e Event
		if target == event.BotUser {
			key = "bot:" + key
			if m.Str("user") == event.Owner || slack.Time(m["ts"]) > slack.Time(w.state["bm_since"]) {
				e = watchMention(m, ch, personal)
			}
			if e != nil && e.Str("kind") == "request" && mt[event.Conversation(e)] == nil {
				mt[event.Conversation(e)] = Event{"last": m.Str("ts"), "act": slack.Time(m["ts"])}
			}
		} else if !personal && m.Str("user") != event.Owner {
			e = watchEvent(m, ch, "", "mention")
		}
		if e != nil {
			e["channel_name"] = c.Str("name")
			if err := w.emit(e); err != nil {
				return err
			}
		}
		seen = append(seen, key)
	}
	w.state["mseen"] = seen[max(0, len(seen)-300):]
	return nil
}

// missed finds the owner's replies in threads too old for the parent listing.
// They reach the bot only by socket, so one sent while it was down was lost.
// Search only points at the thread: the message itself is read from Slack.
func (w *slackWatcher) missed(ctx context.Context) error {
	if w.db == nil {
		return nil
	}
	// Search indexes with some delay, hence the overlap. The queue tells what is known.
	floor := max(slack.Time(w.state["own"])-600, slack.Time(w.baseline), slack.Time(w.state["start"]))
	last := slack.Time(w.state["own"])
	threads := map[string]float64{}
	for page := 1; page <= 10; page++ {
		r, err := w.api(ctx, "token", "search.messages", Event{"query": "from:<@" + event.Owner + ">", "sort": "timestamp", "sort_dir": "desc", "count": 100, "page": page})
		if err != nil {
			return err
		}
		result := base.Map(r["messages"])
		items := base.Items(result["matches"])
		reached := false
		for _, m := range items {
			at := slack.Time(m["ts"])
			if at <= floor {
				reached = true
				break
			}
			last = max(last, at)
			ch, thread := base.Map(m["channel"]).Str("id"), event.Thread(m)
			if m.Str("user") != event.Owner || !event.OwnerHome(ch) || thread == m.Str("ts") {
				continue
			}
			known, err := w.known(Event{"kind": "request", "channel": ch, "ts": m.Str("ts")})
			if err != nil {
				return err
			}
			key := ch + ":" + thread
			if first, ok := threads[key]; !known && (!ok || at < first) {
				threads[key] = at
			}
		}
		if reached || len(items) < 100 || slack.Time(base.Map(result["paging"])["pages"]) <= float64(page) {
			break
		}
	}
	var found []Event
	for key, first := range threads {
		ch, thread, _ := strings.Cut(key, ":")
		since := floor
		if ch == event.WorkChannel() {
			// Messages sent before the owner chose the channel are not requests.
			since = max(since, slack.Time(base.Map(w.state["work"])["since"]))
		}
		rows, err := w.messages(ctx, "bot_token", ch, thread, slack.Stamp(time.UnixMicro(int64(max(since, first-1)*1e6))))
		if err != nil {
			return err
		}
		for _, m := range rows {
			e := watchEvent(m, ch, thread, "request")
			if e == nil {
				continue
			}
			known, err := w.known(e)
			if err != nil {
				return err
			}
			if !known {
				found = append(found, e)
			}
		}
	}
	slackSort(found)
	for _, e := range found {
		if err := w.emit(e); err != nil {
			return err
		}
	}
	w.state["own"] = slack.Stamp(time.UnixMicro(int64(last * 1e6)))
	return nil
}

func (w *slackWatcher) known(e Event) (bool, error) {
	var n int
	err := w.db.QueryRow("SELECT count(*) FROM jobs WHERE event_key=?", event.Key(e)).Scan(&n)
	return n > 0, err
}
func (w *slackWatcher) otherDM(ctx context.Context, refresh bool) error {
	if refresh || len(w.ids) == 0 {
		list, err := w.pages(ctx, "token", "conversations.list", "channels", Event{"types": "im,mpim", "limit": 200, "exclude_archived": true}, 20)
		if err != nil && watchTransient(err) != nil {
			return err
		}
		if err == nil && len(list) > 0 {
			var ids []string
			for _, c := range list {
				if !c.Has("is_user_deleted") && c.Str("id") != "" {
					ids = append(ids, c.Str("id"))
				}
			}
			if err = base.Save(filepath.Join(w.root, "dm_ids.txt"), strings.Join(ids, " ")); err != nil {
				return err
			}
			w.ids = ids
		}
	}
	ch := base.Map(w.state["ch"])
	var hot, cold []string
	cutoff := float64(time.Now().Add(-72 * time.Hour).Unix())
	for _, cid := range w.ids {
		if cid == event.BotDM || cid == event.SelfDM {
			continue
		}
		if slack.Time(base.Map(ch[cid])["act"]) > cutoff {
			hot = append(hot, cid)
		} else {
			cold = append(cold, cid)
		}
	}
	sort.Slice(hot, func(i, j int) bool {
		return slack.Time(base.Map(ch[hot[i]])["act"]) > slack.Time(base.Map(ch[hot[j]])["act"])
	})
	if len(hot) > 12 {
		cold = append(cold, hot[12:]...)
		hot = hot[:12]
	}
	if len(cold) > 0 {
		start := int(slack.Time(w.state["rr"])) % len(cold)
		for i := 0; i < min(len(cold), 8); i++ {
			hot = append(hot, cold[(start+i)%len(cold)])
		}
		w.state["rr"] = (start + 8) % len(cold)
	}
	for _, cid := range hot {
		item := base.Map(ch[cid])
		if item == nil {
			item = Event{"last": w.state["start"], "act": 0}
			ch[cid] = item
		}
		msgs, err := w.messages(ctx, "token", cid, "", item.Str("last"))
		if err != nil {
			if watchTransient(err) != nil {
				return err
			}
			continue
		}
		for _, m := range msgs {
			var e Event
			if m.Str("user") == event.Owner {
				e = watchMention(m, cid, true)
			} else if event.Mention.MatchString(m.Str("text")) {
				// The owner is in this DM and sees the mention, so the bot acts on it.
				if e = watchEvent(m, cid, event.Thread(m), "bot_mention"); e != nil {
					e["_owner_dm"] = true
					e["_personal_dm"] = true
				}
			} else {
				e = watchEvent(m, cid, "", "incoming")
			}
			if err = w.emit(e); err != nil {
				return err
			}
			item["last"] = m.Str("ts")
			item["act"] = slack.Time(m["ts"])
		}
	}
	return nil
}
func (w *slackWatcher) poll(ctx context.Context, cycle int) error {
	if err := w.direct(ctx, "bot_token", event.BotDM, &w.botLast); err != nil {
		return err
	}
	if err := w.direct(ctx, "token", event.SelfDM, &w.selfLast); err != nil {
		return err
	}
	if err := watchTransient(w.work(ctx, cycle%6 == 0)); err != nil {
		return err
	}
	if cycle%6 == 0 {
		if err := watchTransient(w.missed(ctx)); err != nil {
			return err
		}
	}
	fast := !w.connected.Load()
	if !fast || cycle%2 == 0 {
		if err := w.threads(ctx, cycle%6 == 0); err != nil {
			return err
		}
		for _, id := range []string{event.BotUser, event.Owner} {
			if err := w.search(ctx, id); err != nil {
				return err
			}
		}
	}
	if !fast || cycle%3 == 0 {
		if err := w.mirrors(ctx, cycle); err != nil {
			return err
		}
	}
	if cycle%6 == 0 {
		if err := w.otherDM(ctx, cycle%60 == 0); err != nil {
			return err
		}
	}
	if ctx.Err() != nil {
		return fmt.Errorf("watcher: %w", ctx.Err())
	}
	return nil
}
