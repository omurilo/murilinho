package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func (w *slackWatcher) mirrorSave() error {
	return watchSave(filepath.Join(w.root, "mirror_threads.json"), w.mirror)
}
func (w *slackWatcher) addIM(c Event) {
	ims := slackMap(w.mirror["ims"])
	ch, uid := c.str("id"), c.str("user")
	if ch == "" || ch == botDM || uid == "" || uid == owner || uid == "USLACKBOT" || uid == botUser || ims[ch] != nil || c.has("is_user_deleted") {
		return
	}
	base := w.mirror.str("floor")
	if created := slackTime(c["created"]) - 1; created > slackTime(base) {
		base = slackStamp(time.Unix(int64(created), 0))
	}
	ims[ch] = Event{"user": uid, "last": base, "base": base, "act": time.Now().Unix(), "th": Event{}}
}
func (w *slackWatcher) discoverIM(ctx context.Context) error {
	if data, err := os.ReadFile(filepath.Join(w.root, "bot_ims.txt")); err == nil {
		for _, cid := range strings.Fields(string(data)) {
			if cid == botDM || slackMap(w.mirror["ims"])[cid] != nil {
				continue
			}
			r, err := w.api(ctx, "bot_token", "conversations.info", Event{"channel": cid})
			if err != nil && watchTransient(err) != nil {
				return err
			}
			c := slackMap(r["channel"])
			if c.has("is_im") {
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
	w.mirror["disc"] = slackStamp(time.Now())
	return w.mirrorSave()
}
func (w *slackWatcher) mirrorName(ctx context.Context, uid string) string {
	names := slackMap(w.mirror["names"])
	if n := names.str(uid); n != "" {
		return n
	}
	r, err := w.api(ctx, "token", "users.info", Event{"user": uid})
	if err == nil {
		profile := slackMap(slackMap(r["user"])["profile"])
		for _, k := range []string{"display_name", "real_name"} {
			if n := profile.str(k); n != "" {
				names[uid] = n
				return n
			}
		}
	}
	return uid
}

// Record the intention before calling Slack. An ambiguous acknowledgment must
// be investigated rather than turning a restart into a second notification.
func (w *slackWatcher) mirrorPost(ctx context.Context, key, body, thread string) (string, error) {
	pending := slackMap(w.mirror["pending"])
	if pending[key] != nil {
		return "", nil
	}
	pending[key] = slackStamp(time.Now())
	if err := w.mirrorSave(); err != nil {
		return "", err
	}
	p := Event{"channel": botDM, "text": slackClip(body, 3900), "metadata": Event{"event_type": "dm_mirror", "event_payload": Event{"src": "watch_all"}}, "unfurl_links": false, "unfurl_media": false, "client_msg_id": clientMessageID("mirror:" + key)}
	if thread != "" {
		p["thread_ts"] = thread
	}
	res, err := w.api(ctx, "bot_token", "chat.postMessage", p)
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
	if res.str("ts") == "" {
		return "", nil
	}
	delete(pending, key)
	return res.str("ts"), nil
}
func (w *slackWatcher) mirrorOne(ctx context.Context, ch string, item, msg Event, thread string) error {
	ts, uid := msg.str("ts"), item.str("user")
	if !watchHuman(msg) && msg.str("user") != botUser && !msg.has("bot_id") {
		return nil
	}
	switch msg.str("subtype") {
	case "", "file_share", "thread_broadcast", "bot_message":
	default:
		return nil
	}
	threads := slackMap(w.mirror["threads"])
	t := threads.str(uid)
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
		if err := w.emit(e); err != nil {
			return err
		}
	}
	if t != "" {
		author := name
		if msg.has("bot_id") || msg.str("user") == botUser {
			author = agentName
		}
		body := "<@" + owner + "> "
		if thread != "" {
			body += "_(thread)_ "
		}
		body += "*" + author + ":* " + msg.str("text")
		for _, file := range slackItems(msg["files"]) {
			link := file.str("permalink")
			if link == "" {
				resp, _ := w.api(ctx, "bot_token", "chat.getPermalink", Event{"channel": ch, "message_ts": ts})
				link = resp.str("permalink")
			}
			body += "\n:paperclip: " + file.str("name") + " " + link
		}
		if _, err := w.mirrorPost(ctx, ch+":"+ts, body, t); err != nil {
			return err
		}
	}
	return nil
}

func (w *slackWatcher) mirrors(ctx context.Context, cycle int) error {
	if cycle%6 == 0 {
		if err := w.discoverIM(ctx); err != nil {
			return err
		}
	}
	cutoff := float64(time.Now().Add(-48 * time.Hour).Unix())
	for ch, v := range slackMap(w.mirror["ims"]) {
		item := slackMap(v)
		if item == nil || ch == botDM || item.str("user") == owner || item.str("user") == "" {
			continue
		}
		if cycle%12 != 0 && slackTime(item["act"]) < float64(time.Now().Add(-2*time.Hour).Unix()) {
			continue
		}
		th := slackMap(item["th"])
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
		slackSort(parents)
		if len(parents) > 0 && slackTime(parents[0]["ts"]) > slackTime(item["last"]) && len(parents) >= 100 {
			parents, err = w.messages(ctx, "bot_token", ch, "", item.str("last"))
			if err != nil {
				if watchTransient(err) != nil {
					return err
				}
				continue
			}
		}
		for _, m := range parents {
			ts := m.str("ts")
			if ts == "" {
				continue
			}
			if slackTime(ts) > slackTime(item["last"]) {
				if err = w.mirrorOne(ctx, ch, item, m, ""); err != nil {
					return err
				}
				item["last"] = ts
				item["act"] = max(slackTime(item["act"]), slackTime(ts))
				if err = w.mirrorSave(); err != nil {
					return err
				}
			}
			latest := slackTime(m["latest_reply"])
			if latest < cutoff {
				continue
			}
			last := th.str(ts)
			if last == "" {
				last = ts
				if slackTime(item["base"]) > slackTime(ts) {
					last = item.str("base")
				}
			}
			if latest <= slackTime(last) {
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
				th[ts] = reply.str("ts")
				item["act"] = max(slackTime(item["act"]), slackTime(reply["ts"]))
				if err = w.mirrorSave(); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
