package listen

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/history"
	"murilinho/internal/slack"
)

func (w *Watcher) mirrorSave() error {
	return base.Save(filepath.Join(w.Root, "mirror_threads.json"), w.mirror)
}
func (w *Watcher) addIM(c Event) {
	ims := base.Map(w.mirror["ims"])
	ch, uid := c.Str("id"), c.Str("user")
	if ch == "" || ch == event.BotDM || uid == "" || uid == event.Owner || uid == "USLACKBOT" || uid == event.BotUser || ims[ch] != nil || c.Has("is_user_deleted") {
		return
	}
	since := w.mirror.Str("floor")
	if created := slack.Time(c["created"]) - 1; created > slack.Time(since) {
		since = slack.Stamp(time.Unix(int64(created), 0))
	}
	ims[ch] = Event{"user": uid, "last": since, "base": since, "act": time.Now().Unix(), "th": Event{}}
}
func (w *Watcher) discoverIM(ctx context.Context) error {
	if data, err := os.ReadFile(filepath.Join(w.Root, "bot_ims.txt")); err == nil {
		for _, cid := range strings.Fields(string(data)) {
			if cid == event.BotDM || base.Map(w.mirror["ims"])[cid] != nil {
				continue
			}
			r, err := w.API(ctx, "bot_token", "conversations.info", Event{"channel": cid})
			if err != nil && watchTransient(err) != nil {
				return err
			}
			c := base.Map(r["channel"])
			if c.Has("is_im") {
				w.addIM(c)
			}
		}
	}
	list, err := w.pages(ctx, "bot_token", "users.conversations", "channels", Event{"types": "im", "limit": 200, "exclude_archived": true}, 20)
	if err != nil {
		return watchTransient(err)
	}
	for _, c := range list {
		w.addIM(c)
	}
	w.mirror["disc"] = slack.Stamp(time.Now())
	return w.mirrorSave()
}
func (w *Watcher) mirrorName(ctx context.Context, uid string) string {
	names := base.Map(w.mirror["names"])
	if n := names.Str(uid); n != "" {
		return n
	}
	r, err := w.API(ctx, "token", "users.info", Event{"user": uid})
	if err == nil {
		profile := base.Map(base.Map(r["user"])["profile"])
		for _, k := range []string{"display_name", "real_name"} {
			if n := profile.Str(k); n != "" {
				names[uid] = n
				return n
			}
		}
	}
	return uid
}

// Record the intention before calling Slack. An ambiguous acknowledgment must
// be investigated rather than turning a restart into a second notification.
func (w *Watcher) mirrorPost(ctx context.Context, key, body, thread string) (string, error) {
	pending := base.Map(w.mirror["pending"])
	if pending[key] != nil {
		return "", nil
	}
	pending[key] = slack.Stamp(time.Now())
	if err := w.mirrorSave(); err != nil {
		return "", err
	}
	p := Event{"channel": event.BotDM, "text": base.Clip(body, 3900), "metadata": Event{"event_type": "dm_mirror", "event_payload": Event{"src": "watch_all"}}, "unfurl_links": false, "unfurl_media": false, "client_msg_id": slack.MessageID("mirror:" + key)}
	if thread != "" {
		p["thread_ts"] = thread
	}
	res, err := w.API(ctx, "bot_token", "chat.postMessage", p)
	if err != nil {
		if res["ok"] == false {
			delete(pending, key)
			if saveErr := w.mirrorSave(); saveErr != nil {
				return "", saveErr
			}
			return "", err
		}
		return "", watchTransient(err)
	}
	if res.Str("ts") == "" {
		return "", nil
	}
	delete(pending, key)
	return res.Str("ts"), nil
}
func (w *Watcher) mirrorOne(ctx context.Context, ch string, item, msg Event, thread string) error {
	ts, uid := msg.Str("ts"), item.Str("user")
	if !watchHuman(msg) && msg.Str("user") != event.BotUser && !msg.Has("bot_id") {
		return nil
	}
	switch msg.Str("subtype") {
	case "", "file_share", "thread_broadcast", "bot_message":
	default:
		return nil
	}
	threads := base.Map(w.mirror["threads"])
	t := threads.Str(uid)
	name := w.mirrorName(ctx, uid)
	if t == "" {
		var err error
		t, err = w.mirrorPost(ctx, "root:"+uid, "DM com "+name+" (<@"+uid+">)", "")
		if err != nil {
			return err
		}
		if t != "" {
			threads[uid] = t
			if err = w.mirrorSave(); err != nil {
				return err
			}
		}
	}
	if e := watchEvent(msg, ch, thread, "bot_dm"); e != nil {
		e["mirror_thread_ts"] = t
		e["name"] = name
		if err := w.Emit(e); err != nil {
			return err
		}
	}
	if t != "" {
		author := name
		if msg.Has("bot_id") || msg.Str("user") == event.BotUser {
			author = event.BotName
		}
		body := "<@" + event.Owner + "> "
		if thread != "" {
			body += "_(thread)_ "
		}
		body += "*" + author + ":* " + msg.Str("text")
		for _, file := range base.Items(msg["files"]) {
			link := file.Str("permalink")
			if link == "" {
				resp, _ := w.API(ctx, "bot_token", "chat.getPermalink", Event{"channel": ch, "message_ts": ts})
				link = resp.Str("permalink")
			}
			body += "\n:paperclip: " + file.Str("name") + " " + link
		}
		if _, err := w.mirrorPost(ctx, ch+":"+ts, body, t); err != nil {
			return err
		}
	}
	return nil
}

func (w *Watcher) mirrors(ctx context.Context, cycle int) error {
	if cycle%6 == 0 {
		if err := w.discoverIM(ctx); err != nil {
			return err
		}
	}
	cutoff := float64(time.Now().Add(-48 * time.Hour).Unix())
	for ch, v := range base.Map(w.mirror["ims"]) {
		item := base.Map(v)
		if item == nil || ch == event.BotDM || item.Str("user") == event.Owner || item.Str("user") == "" {
			continue
		}
		if cycle%12 != 0 && slack.Time(item["act"]) < float64(time.Now().Add(-2*time.Hour).Unix()) {
			continue
		}
		th := base.Map(item["th"])
		if th == nil {
			th = Event{}
			item["th"] = th
		}
		parents, err := w.parents(ctx, ch, false)
		if err != nil {
			if watchTransient(err) != nil {
				return err
			}
			continue
		}
		history.Sort(parents)
		if len(parents) > 0 && slack.Time(parents[0]["ts"]) > slack.Time(item["last"]) && len(parents) >= 100 {
			parents, err = w.messages(ctx, "bot_token", ch, "", item.Str("last"))
			if err != nil {
				if watchTransient(err) != nil {
					return err
				}
				continue
			}
		}
		for _, m := range parents {
			ts := m.Str("ts")
			if ts == "" {
				continue
			}
			if slack.Time(ts) > slack.Time(item["last"]) {
				if err = w.mirrorOne(ctx, ch, item, m, ""); err != nil {
					return err
				}
				item["last"] = ts
				item["act"] = max(slack.Time(item["act"]), slack.Time(ts))
				if err = w.mirrorSave(); err != nil {
					return err
				}
			}
			latest := slack.Time(m["latest_reply"])
			if latest < cutoff {
				continue
			}
			last := th.Str(ts)
			if last == "" {
				last = ts
				if slack.Time(item["base"]) > slack.Time(ts) {
					last = item.Str("base")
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
			for _, reply := range msgs {
				if err = w.mirrorOne(ctx, ch, item, reply, ts); err != nil {
					return err
				}
				th[ts] = reply.Str("ts")
				item["act"] = max(slack.Time(item["act"]), slack.Time(reply["ts"]))
				if err = w.mirrorSave(); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
