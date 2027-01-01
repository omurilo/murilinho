package app

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"sort"
	"strings"
	"time"

	"murilinho/internal/base"
	"murilinho/internal/slack"
)

func slackOwnerRequest(e Event) bool {
	return owner != "" && e.Str("kind") == "request" && e.Str("user") == owner && !e.Has("bot_id") && !e.Has("bot")
}
func slackPersonal(e Event) bool {
	return slackOwnerRequest(e) && (strings.HasPrefix(e.Str("channel"), "D") || e["_personal_dm"] == true) && e.Str("channel") != botDM
}

// slackOwnerDM reports a DM of the owner whose context is read with the owner's
// token after confirming the owner is part of it.
func slackOwnerDM(e Event) bool { return slackPersonal(e) || ownerPresent(e) }
func slackVerifyDM(ctx context.Context, api slack.Request, ch string) bool {
	info, err := api(ctx, "token", "conversations.info", Event{"channel": ch})
	c := base.Map(info["channel"])
	if err != nil || c.Str("id") != ch || (c["is_im"] != true && c["is_mpim"] != true) {
		return false
	}
	params := Event{"channel": ch, "limit": 100}
	for attempt := 0; attempt < 10; attempt++ {
		r, err := api(ctx, "token", "conversations.members", params)
		if err != nil {
			return false
		}
		members, _ := r["members"].([]any)
		for _, u := range members {
			if u == owner {
				return true
			}
		}
		next := slack.Next(r)
		if next == "" || next == params["cursor"] {
			break
		}
		params["cursor"] = next
	}
	return false
}

type slackReader struct {
	api    slack.Request
	asUser bool
}

func (r *slackReader) read(ctx context.Context, e Event, method string, params Event) (Event, error) {
	if r.asUser {
		return r.api(ctx, "token", method, params)
	}
	out, err := r.api(ctx, "bot_token", method, params)
	if err != nil && (out.Str("error") == "channel_not_found" || out.Str("error") == "not_in_channel") && slackOwnerDM(e) && slackVerifyDM(ctx, r.api, e.Str("channel")) {
		r.asUser = true
		e["_context_access"] = "user"
		return r.api(ctx, "token", method, params)
	}
	return out, err
}
func slackSort(rows []Event) {
	sort.SliceStable(rows, func(i, j int) bool { return slack.Time(rows[i]["ts"]) < slack.Time(rows[j]["ts"]) })
}
func slackBound(rows []Event) []Event {
	var out []Event
	total := 0
	for i := len(rows) - 1; i >= 0; i-- {
		m := base.Pick(rows[i], "user", "bot_id", "ts", "thread_ts", "text", "attachments", "files")
		if m.Has("text") {
			m["text"] = base.Clip(m.Str("text"), 4000)
		} else if rows[i].Has("blocks") {
			m["blocks"] = rows[i]["blocks"]
		}
		b, err := json.Marshal(m)
		if err != nil || len(out) >= 12 || total+len(b) > 18000 {
			continue
		}
		total += len(b)
		out = append(out, m)
	}
	slackSort(out)
	if len(rows) > len(out) {
		out = append([]Event{{"history_truncated": true, "note": "Contexto limitado. Leia outra página apenas se necessário."}}, out...)
	}
	return out
}
func slackAttach(e, msg Event) {
	for _, k := range []string{"attachments", "files"} {
		if msg.Has(k) {
			e[k] = msg[k]
		}
	}
}

var slackDecimal = regexp.MustCompile("^[0-9]+([.][0-9]+)?$")

func (r *slackReader) dm(ctx context.Context, e Event, exact bool, cursor, boundary string) (Event, error) {
	if !slackOwnerDM(e) {
		return nil, errors.New("slack:personal_dm_request_required")
	}
	requestTS := e.Str("ts")
	if !slackDecimal.MatchString(requestTS) || len(cursor) > 4096 || boundary != "" && (!slackDecimal.MatchString(boundary) || slack.Time(boundary) >= slack.Time(requestTS)) {
		return nil, errors.New("slack:invalid_page")
	}
	flat := eventThread(e) == requestTS
	method := "conversations.history"
	p := Event{"channel": e.Str("channel"), "latest": requestTS, "inclusive": false, "limit": 6}
	if !flat {
		method = "conversations.replies"
		p["ts"] = eventThread(e)
	}
	if exact {
		p["oldest"] = requestTS
		p["inclusive"] = true
		p["limit"] = 1
		if !flat {
			// Slack can include the parent before the requested reply.
			p["limit"] = 2
		}
	} else {
		if cursor != "" {
			p["cursor"] = cursor
		}
		if boundary != "" {
			if flat {
				p["latest"] = boundary
			} else {
				p["oldest"] = boundary
			}
		}
	}
	result, err := r.read(ctx, e, method, p)
	if err != nil {
		return nil, err
	}
	rows := base.Items(result["messages"])
	if exact {
		for _, m := range rows {
			if m.Str("ts") == requestTS && m.Str("user") == owner && !m.Has("bot_id") && !m.Has("bot") {
				slackAttach(e, m)
				return m, nil
			}
		}
		return nil, errors.New("slack:request_message_not_verified")
	}
	slackSort(rows)
	var visible []Event
	var edge string
	for _, m := range rows {
		ts := m.Str("ts")
		if ts == "" || slack.Time(ts) >= slack.Time(requestTS) {
			continue
		}
		if boundary != "" && ((flat && slack.Time(ts) >= slack.Time(boundary)) || (!flat && slack.Time(ts) <= slack.Time(boundary))) {
			continue
		}
		if edge == "" || !flat {
			edge = ts
		}
		if m.Str("user") != botUser {
			visible = append(visible, m)
		}
	}
	var next any
	if n := slack.Next(result); n != "" && n != cursor {
		next = Event{"cursor": n, "boundary": boundary}
	} else if n == "" && result["has_more"] == true && edge != "" && edge != boundary {
		next = Event{"boundary": edge}
	}
	return Event{"messages": slackBound(visible), "next_page": next, "access": e.Str("_context_access")}, nil
}
func dmPage(ctx context.Context, s slack.Client, e Event, cursor, boundary string) (Event, error) {
	e["_context_access"] = "bot"
	r := slackReader{api: s.Do}
	return r.dm(ctx, e, false, cursor, boundary)
}

// readHistory gives the reader of the messages around a request.
func readHistory(s slack.Client) func(context.Context, Event, string) ([]Event, error) {
	return func(ctx context.Context, e Event, since string) ([]Event, error) { return history(ctx, s, e, since) }
}
func history(ctx context.Context, s slack.Client, e Event, since string) ([]Event, error) {
	if slackOwnerRequest(e) && e.Str("channel") == botDM && e.Has("_menu_click") && (e.Has("_selected") || slack.Time(eventThread(e)) > slack.Time(e["ts"])) {
		return selectedHistory(ctx, s.Do, e)
	}
	before, err := slackHistory(ctx, s.Do, e, since)
	if err != nil {
		return nil, err
	}
	selected, err := selectedHistory(ctx, s.Do, e)
	return append(before, selected...), err
}
func slackHistory(ctx context.Context, api slack.Request, e Event, since string) ([]Event, error) {
	if e.Str("kind") == "incoming" || e.Str("kind") == "mention" {
		return nil, errors.New("slack:personal_event_ignored")
	}
	r := slackReader{api: api}
	e["_context_access"] = "bot"
	e["_context_last_ts"] = e.Str("ts")
	if slackOwnerDM(e) {
		if _, err := r.dm(ctx, e, true, "", ""); err != nil {
			return nil, err
		}
		page, err := r.dm(ctx, e, false, "", "")
		if err != nil {
			return nil, err
		}
		e["_dm_context_next"] = page["next_page"]
		return base.Items(page["messages"]), nil
	}
	until := e.Str("ts")
	if e.Has("_review_resume") || e.Has("_reminder") {
		until = slack.Stamp(time.Now())
	}
	p := Event{"channel": e.Str("channel"), "ts": eventThread(e), "latest": until, "inclusive": true, "limit": 100}
	if since != "" {
		p["oldest"] = since
	}
	// A guest has no engine session, so the bot's own side of the talk comes here.
	guest := !slackOwnerRequest(e)
	var messages []Event
	for i := 0; i < 10; i++ {
		resp, err := r.read(ctx, e, "conversations.replies", p)
		if err != nil {
			return nil, err
		}
		for _, m := range base.Items(resp["messages"]) {
			ts := m.Str("ts")
			if ts == e.Str("ts") {
				slackAttach(e, m)
				continue
			}
			if ts == "" || !guest && m.Str("user") == botUser || slack.Time(ts) <= slack.Time(since) {
				continue
			}
			messages = append(messages, m)
		}
		n := slack.Next(resp)
		if n == "" {
			slackSort(messages)
			if len(messages) > 0 {
				e["_context_last_ts"] = messages[len(messages)-1].Str("ts")
			}
			if !guest {
				return slackBound(messages), nil
			}
			if e.Str("kind") != "bot_dm" {
				return slackSpoken(slackBound(messages)), nil
			}
			earlier, err := slackEarlier(ctx, api, e, until)
			rows := slackSpoken(slackBound(slackMerge(earlier, messages)))
			if err != nil {
				rows = append([]Event{{"note": "Não consegui ler o restante desta DM. Pode haver mensagens suas anteriores."}}, rows...)
			}
			return rows, nil
		}
		if n == p["cursor"] {
			break
		}
		p["cursor"] = n
	}
	return nil, errors.New("slack:thread_too_long")
}

// slackEarlier reads what came before in a DM with the bot. Slack opens a new
// thread for each message typed in the main box, so an answer to something the
// bot sent often arrives in a thread that holds nothing else.
func slackEarlier(ctx context.Context, api slack.Request, e Event, until string) ([]Event, error) {
	ch := e.Str("channel")
	oldest := slack.Stamp(time.Unix(int64(slack.Time(until)), 0).Add(-7 * 24 * time.Hour))
	resp, err := api(ctx, "bot_token", "conversations.history", Event{"channel": ch, "latest": until, "oldest": oldest, "inclusive": false, "limit": 12})
	if err != nil {
		return nil, err
	}
	rows := base.Items(resp["messages"])
	// The latest other thread is the one the person may still be talking about.
	var thread string
	var latest float64
	for _, m := range rows {
		if at := slack.Time(m["latest_reply"]); at > latest && m.Str("ts") != eventThread(e) {
			thread, latest = m.Str("ts"), at
		}
	}
	if thread == "" {
		return rows, nil
	}
	resp, err = api(ctx, "bot_token", "conversations.replies", Event{"channel": ch, "ts": thread, "latest": until, "oldest": oldest, "inclusive": false, "limit": 100})
	return slackMerge(rows, base.Items(resp["messages"])), err
}

func slackMerge(lists ...[]Event) []Event {
	seen := map[string]bool{}
	var out []Event
	for _, list := range lists {
		for _, m := range list {
			if ts := m.Str("ts"); ts != "" && !seen[ts] {
				seen[ts] = true
				out = append(out, m)
			}
		}
	}
	slackSort(out)
	return out
}

// slackSpoken tells the engine which messages are its own.
func slackSpoken(rows []Event) []Event {
	for _, m := range rows {
		if botUser != "" && m.Str("user") == botUser {
			m["author"] = "você"
		}
	}
	return rows
}

func slackReaction(ctx context.Context, api slack.Request, e Event, name string) error {
	if e.Str("channel") == selfDM {
		return nil
	}
	op := "reactions.add"
	if strings.HasPrefix(name, "-") {
		op = "reactions.remove"
		name = strings.TrimPrefix(name, "-")
	}
	r, err := api(ctx, "bot_token", op, Event{"channel": e.Str("channel"), "timestamp": e.Str("ts"), "name": name})
	if r.Str("error") == "already_reacted" || r.Str("error") == "no_reaction" {
		return nil
	}
	return err
}
