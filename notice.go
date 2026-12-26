package main

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// A run grant ends with its execution and is recorded in the same audit trail.
const runSource = "slack-run"

func runApproved(db *sql.DB, run int64, method string, p Event) bool {
	if releasedSecret(method, p) || providerObject(p["input"]).has("dangerouslyDisableSandbox") {
		return false
	}
	var ok bool
	return db.QueryRow("SELECT EXISTS(SELECT 1 FROM task_authorizations a JOIN job_runs r ON r.id=a.provider_run_id WHERE a.provider_run_id=? AND a.scope=? AND a.source=? AND a.status IN ('granted','consumed') AND r.finished IS NULL)", run, nativeScope, runSource).Scan(&ok) == nil && ok
}

func noticeLine(s string, n int) string {
	s, _ = maskText(strings.Join(strings.Fields(mention.ReplaceAllString(s, "")), " "))
	r := []rune(s)
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// The proposal is already masked. The description comes from the engine, so
// it is labelled as such and always shown next to the actual action.
func approvalNotice(label, proposal, request string, job, aid, minutes int64) string {
	return viewText(approvalView(label, proposal, request, job, aid, minutes))
}

// approvalView separates what the owner reads: who asks, why, and the action.
func approvalView(label, proposal, request string, job, aid, minutes int64) Event {
	p := panelDecode(proposal)
	view := Event{
		"title":   fmt.Sprintf("%s · Pedido #%d · Aprovação #%d", label, job, aid),
		"request": noticeLine(request, 120),
		"foot":    fmt.Sprintf("Expira em %s. Também aceita autorizar #%d #%d ou negar #%d #%d.", ttlText(minutes), job, aid, job, aid),
	}
	if p.str("target") != "" && p.str("text") != "" && p["input"] == nil {
		_, body := messageNotice(p)
		view["info"], view["code"], _ = strings.Cut(body, "\n\n")
		return view
	}
	in := providerObject(p["input"])
	first := func(values ...string) string {
		for _, v := range values {
			if strings.TrimSpace(v) != "" {
				return v
			}
		}
		return ""
	}
	action := first(in.str("command"), p.str("command"), in.str("file_path"), in.str("notebook_path"), in.str("url"))
	if in.str("command") == "" && in.str("file_path") != "" {
		action += filePreview(in)
	}
	if changes := slackItems(p["changes"]); action == "" && len(changes) > 0 {
		var paths []string
		for _, c := range changes {
			paths = append(paths, c.str("path"))
		}
		action = strings.Join(paths, "\n")
	}
	if action == "" {
		action = panelJSON(in)
	}
	if r := []rune(action); len(r) > 900 {
		action, view["cut"] = string(r[:900]), fmt.Sprintf("[+%d caracteres, veja no painel]", len(r)-900)
	}
	view["why"], view["code"] = noticeLine(first(in.str("description"), p.str("reason")), 200), action
	return view
}

// filePreview shows what an edit removes and adds, or what a new file holds.
func filePreview(in Event) string {
	mark := func(sign, text string) string {
		if text == "" {
			return ""
		}
		return "\n" + sign + strings.ReplaceAll(strings.TrimSuffix(text, "\n"), "\n", "\n"+sign)
	}
	out := mark("- ", in.str("old_string")) + mark("+ ", in.str("new_string"))
	if out == "" {
		out = mark("+ ", in.str("content"))
	}
	if out != "" {
		out = "\n" + out
	}
	return out
}

// viewText is the plain version, used by notifications and as a fallback.
func viewText(v Event) string {
	out := v.str("title")
	if v.str("lead") != "" {
		out = v.str("lead") + "\n" + out
	}
	if v.str("request") != "" {
		out += "\nPedido: " + v.str("request")
	}
	if v.str("why") != "" {
		out += "\nMotivo, segundo o motor: " + v.str("why")
	}
	if v.str("info") != "" {
		out += "\n" + v.str("info")
	}
	out += "\n\n" + v.str("code")
	if v.str("cut") != "" {
		out += "\n" + v.str("cut")
	}
	if v.str("foot") != "" {
		out += "\n\n" + v.str("foot")
	}
	return out
}

// viewBlock uses rich text because its content is literal: nothing in a
// command can close the code block, mention someone or become a link.
func viewBlock(v Event) Event {
	text := func(s string, style string) Event {
		e := Event{"type": "text", "text": s}
		if style != "" {
			e["style"] = Event{style: true}
		}
		return e
	}
	line := func(parts ...Event) Event { return Event{"type": "rich_text_section", "elements": parts} }
	out := []Event{}
	if v.str("lead") != "" {
		out = append(out, line(text(v.str("lead")+"\n", "")))
	}
	out = append(out, line(text(v.str("title")+"\n", "bold")))
	for _, f := range [][2]string{{"request", "Pedido: "}, {"why", "Motivo, segundo o motor: "}} {
		if v.str(f[0]) != "" {
			out = append(out, line(text(f[1], "bold"), text(v.str(f[0])+"\n", "")))
		}
	}
	if v.str("info") != "" {
		out = append(out, line(text(v.str("info")+"\n", "")))
	}
	if strings.TrimSpace(v.str("code")) != "" {
		out = append(out, Event{"type": "rich_text_preformatted", "elements": []Event{text(v.str("code"), "")}})
	}
	if v.str("cut") != "" {
		out = append(out, line(text(v.str("cut")+"\n", "italic")))
	}
	if v.str("foot") != "" {
		out = append(out, line(text(v.str("foot"), "italic")))
	}
	return Event{"type": "rich_text", "elements": out}
}

// waiting keeps the original thread informed while the decision is pending.
func (r Runtime) waiting(ctx context.Context, e Event, ask func() bool) bool {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	set := func(status string) {
		c, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer stop()
		_, _ = (Slack{Root: r.Root}).Call(c, "assistant.threads.setStatus", Event{"channel_id": e.str("channel"), "thread_ts": e.thread(), "status": status})
	}
	where := "na DM"
	if place, _ := approvalPlace(e); place == e.str("channel") {
		where = "aqui"
	} else if place != botDM {
		where = "no canal de trabalho"
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(time.Minute)
		defer tick.Stop()
		for {
			if slackOwnerRequest(e) {
				set("aguardando tua aprovação " + where + "…")
			} else {
				set("aguardando aprovação…")
			}
			select {
			case <-ctx.Done():
				set("está pensando…")
				return
			case <-tick.C:
			}
		}
	}()
	ok := ask()
	cancel()
	<-done
	return ok
}
