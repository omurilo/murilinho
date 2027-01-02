package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/history"
	"murilinho/internal/slack"
	"murilinho/internal/store"
)

var watchConversation = regexp.MustCompile(`(?is)^acompanhar\s+(thread|dm)(?:\s+(.+))?$`)
var archivePath = regexp.MustCompile(`^/archives/([CDG][A-Z0-9]+)(?:/p([0-9]{16}))?/?$`)

// Resolve only a Slack permalink or explicit screen context, never a channel
// name inferred from the last conversation. Empty root means the entire DM.
func watchTarget(e Event, kind, raw string) (string, string) {
	var ch, root string
	if raw == "" || strings.EqualFold(raw, "aqui") {
		ref := obj(e["_screen"])
		ch, root = ref.Str("channel"), ref.Str("thread_ts")
	} else {
		if strings.HasPrefix(raw, "<") && strings.HasSuffix(raw, ">") {
			raw, _, _ = strings.Cut(raw[1:len(raw)-1], "|")
		}
		u, err := url.Parse(strings.ReplaceAll(raw, "&amp;", "&"))
		if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || !(u.Host == "slack.com" || strings.HasSuffix(u.Host, ".slack.com")) {
			return "", ""
		}
		m := archivePath.FindStringSubmatch(u.Path)
		if m == nil {
			return "", ""
		}
		ch = m[1]
		if m[2] != "" {
			root = m[2][:10] + "." + m[2][10:]
			if q := u.Query(); q.Has("thread_ts") {
				root = q.Get("thread_ts")
			}
		}
	}
	if !event.SlackID.MatchString(ch) || !strings.Contains("CDG", ch[:1]) || ch == event.BotDM || ch == event.SelfDM {
		return "", ""
	}
	if event.PanelOnly() {
		return "", "" // there is no Slack to read
	}
	if kind == "dm" {
		return ch, ""
	}
	if !slack.FullTS.MatchString(root) {
		return "", ""
	}
	return ch, root
}

func conversationCommand(tx *sql.Tx, id int64, e Event, text string) (string, error) {
	if !event.FromOwner(e) || e.Str("channel") != event.BotDM || e.Has("edited") || e.Has("files") || e.Has("_review_resume") {
		return "", nil
	}
	if strings.EqualFold(text, "acompanhamentos") {
		rows, err := tx.Query(`SELECT job,case when root='' then 'DM' else 'Thread' end,destination,expires FROM agent_thread_watch WHERE due>0 AND expires>?1
 UNION ALL SELECT job,'PR',thread,expires FROM agent_watches WHERE next>0 AND expires>?1 ORDER BY 1 DESC LIMIT 25`, store.Now())
		if err != nil {
			return "", err
		}
		defer rows.Close()
		var lines []string
		for rows.Next() {
			var job int64
			var label, dest string
			var expires float64
			if err := rows.Scan(&job, &label, &dest, &expires); err != nil {
				return "", err
			}
			lines = append(lines, fmt.Sprintf("#%d · %s · até %s · <https://slack.com/archives/%s/p%s|Abrir pedido>", job, label, time.Unix(int64(expires), 0).In(time.FixedZone("BRT", -3*3600)).Format("02/01 15h04"), event.BotDM, strings.ReplaceAll(dest, ".", "")))
		}
		if err := rows.Err(); err != nil {
			return "", err
		}
		if len(lines) == 0 {
			return "Nenhum acompanhamento ativo.", nil
		}
		return strings.Join(lines, "\n") + "\nPara encerrar, use parar acompanhamento #N.", nil
	}
	m := watchConversation.FindStringSubmatch(text)
	if m == nil {
		return "", nil
	}
	kind := strings.ToLower(m[1])
	ch, root := watchTarget(e, kind, strings.TrimSpace(m[2]))
	if ch == "" {
		return "Cole o link de uma mensagem do Slack depois de acompanhar " + kind + ".", nil
	}
	return registerConversation(tx, id, e, ch, root)
}

func registerConversation(tx *sql.Tx, id int64, e Event, ch, root string) (string, error) {
	if !slack.FullTS.MatchString(event.Thread(e)) || !slack.FullTS.MatchString(e.Str("ts")) {
		return "Envie o pedido na DM do bot.", nil
	}
	now := store.Now()
	var active int64
	err := tx.QueryRow("SELECT job FROM agent_thread_watch WHERE channel=? AND root=? AND due>0 AND expires>? LIMIT 1", ch, root, now).Scan(&active)
	if err == nil {
		return fmt.Sprintf("Já existe o acompanhamento #%d. Para encerrar, use parar acompanhamento #%d.", active, active), nil
	}
	if err != sql.ErrNoRows {
		return "", err
	}
	_, err = tx.Exec("INSERT INTO agent_thread_watch(job,channel,root,destination,seen,due,expires) VALUES(?,?,?,?,?,?,?)", id, ch, root, event.Thread(e), e.Str("ts"), now, now+86400)
	kind := "thread"
	if root == "" {
		kind = "DM"
	}
	return fmt.Sprintf("Acompanhamento #%d da %s por 24 h. Vou verificar o acesso e avisar aqui com a quantidade e o link. Para encerrar, use parar acompanhamento #%d.", id, kind, id), err
}

// Read an entire interval before advancing the cursor. History is newest
// first and replies oldest first. Keep only timestamps, never message text.
func conversationBatch(ctx context.Context, api slack.Request, ch, root, seen string) (string, string, int, string) {
	reader := history.Reader{API: api}
	e := Event{"channel": ch, "user": event.Owner, "kind": "request"}
	// An MPIM can have a C or G ID. User access still requires the
	// conversation type and membership checks in slackReader.read.
	if root != "" && ch != event.BotDM {
		e["_personal_dm"] = true
	}
	method := "conversations.replies"
	p := Event{"channel": ch, "ts": root, "oldest": seen, "latest": slack.Stamp(time.Now()), "inclusive": false, "limit": 100}
	if root == "" {
		var verifyErr error
		verify := func(ctx context.Context, identity, method string, args map[string]any) (Event, error) {
			page, err := api(ctx, identity, method, args)
			verifyErr = err
			return page, err
		}
		if !history.VerifyDM(ctx, verify, ch) {
			if verifyErr != nil && (slack.Unanswered(verifyErr) || errors.Is(verifyErr, slack.ErrOffline)) {
				return seen, "", 0, "unavailable"
			}
			return seen, "", 0, "unverified_dm"
		}
		reader.AsUser = true
		method = "conversations.history"
		delete(p, "ts")
	}
	newest, first := seen, ""
	unique := map[string]bool{}
	for i := 0; i < 20; i++ {
		page, err := reader.Read(ctx, e, method, p)
		if err != nil {
			code := page.Str("error")
			if code == "" {
				code = "unavailable"
			}
			return seen, "", 0, code
		}
		for _, msg := range base.Items(page["messages"]) {
			ts := msg.Str("ts")
			if !slack.FullTS.MatchString(ts) || ts <= seen || ts == root {
				continue
			}
			if ts > newest {
				newest = ts
			}
			if msg.Str("user") == event.Owner || msg.Str("user") == event.BotUser || msg.Has("bot_id") || msg.Str("user") == "" {
				continue
			}
			unique[ts] = true
			if first == "" || ts < first {
				first = ts
			}
		}
		cursor := slack.Next(page)
		if cursor == "" && page["has_more"] != true {
			return newest, first, len(unique), ""
		}
		if cursor == "" && page["has_more"] == true && len(base.Items(page["messages"])) > 0 {
			rows := base.Items(page["messages"])
			boundary := rows[len(rows)-1].Str("ts")
			if !slack.FullTS.MatchString(boundary) {
				break
			}
			field := "oldest"
			if root == "" {
				field = "latest"
			}
			if p[field] == boundary {
				break
			}
			delete(p, "cursor")
			p[field] = boundary
			continue
		}
		if cursor == "" || cursor == p["cursor"] {
			break
		}
		p["cursor"] = cursor
	}
	return seen, "", 0, "incomplete"
}
