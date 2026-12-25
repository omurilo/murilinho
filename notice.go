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
	if touchesSecret(p) || providerObject(p["input"]).has("dangerouslyDisableSandbox") {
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
func approvalNotice(label, proposal, request string, job, aid int64) string {
	p := panelDecode(proposal)
	if p.str("target") != "" && p.str("text") != "" && p["input"] == nil {
		_, body := messageNotice(p)
		out := fmt.Sprintf("%s · Pedido #%d · Aprovação #%d", label, job, aid)
		if v := noticeLine(request, 120); v != "" {
			out += "\nPedido: " + v
		}
		return out + "\n" + body + fmt.Sprintf("\n\nExpira em 15 minutos. Também aceita autorizar #%d #%d ou negar #%d #%d.", job, aid, job, aid)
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
	why := first(in.str("description"), p.str("reason"))
	action := first(in.str("command"), p.str("command"), in.str("file_path"), in.str("notebook_path"), in.str("url"))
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
	cut := ""
	if r := []rune(action); len(r) > 900 {
		action, cut = string(r[:900]), fmt.Sprintf("\n[+%d caracteres, veja no painel]", len(r)-900)
	}
	out := fmt.Sprintf("%s · Pedido #%d · Aprovação #%d", label, job, aid)
	if v := noticeLine(request, 120); v != "" {
		out += "\nPedido: " + v
	}
	if v := noticeLine(why, 200); v != "" {
		out += "\nMotivo, segundo o motor: " + v
	}
	return out + "\n\n" + action + cut + fmt.Sprintf("\n\nExpira em 15 minutos. Também aceita autorizar #%d #%d ou negar #%d #%d.", job, aid, job, aid)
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
