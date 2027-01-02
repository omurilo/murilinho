package approval

import (
	"database/sql"
	"fmt"
	"regexp"
	"strings"

	"murilinho/internal/activity"
	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/rules"
)

// RunSource marks an approval that released the whole request.
//
// A run grant ends with its execution and is recorded in the same audit trail.
const RunSource = "slack-run"

// RunCovers reports an action covered by such a release.
func RunCovers(db *sql.DB, run int64, method string, p Event) bool {
	if rules.OpensSecret(method, p) || base.Map(p["input"]).Has("dangerouslyDisableSandbox") {
		return false
	}
	var ok bool
	return db.QueryRow("SELECT EXISTS(SELECT 1 FROM task_authorizations a JOIN job_runs r ON r.id=a.provider_run_id WHERE a.provider_run_id=? AND a.scope=? AND a.source=? AND a.status IN ('granted','consumed') AND r.finished IS NULL)", run, ToolScope, RunSource).Scan(&ok) == nil && ok
}

// Line is a text in one line, masked and cut.
func Line(s string, n int) string {
	s, _ = rules.MaskText(strings.Join(strings.Fields(event.Mention.ReplaceAllString(s, "")), " "))
	r := []rune(s)
	if len(r) > n {
		s = string(r[:n])
		// Half a mention would show as a raw ID.
		if i := strings.LastIndex(s, "<@"); i >= 0 && !strings.Contains(s[i:], ">") {
			s = s[:i]
		}
		return s + "…"
	}
	return s
}

var personMention = regexp.MustCompile(`<@([UW][A-Z0-9]{5,})(?:\|[^<>]*)?>`)

// People turns the person mentions of a line into elements Slack shows by
// name. Everything else stays literal, including channel and group mentions.
func People(s, style string) []Event {
	var out []Event
	text := func(s string) {
		if s == "" {
			return
		}
		e := Event{"type": "text", "text": s}
		if style != "" {
			e["style"] = Event{style: true}
		}
		out = append(out, e)
	}
	at := 0
	for _, m := range personMention.FindAllStringSubmatchIndex(s, -1) {
		text(s[at:m[0]])
		out = append(out, Event{"type": "user", "user_id": s[m[2]:m[3]]})
		at = m[1]
	}
	text(s[at:])
	return out
}

// mentioned lists, once each, the people a message notifies.
func mentioned(s string) string {
	var out []string
	for _, m := range personMention.FindAllStringSubmatch(s, -1) {
		if who := "<@" + m[1] + ">"; !base.In(who, out...) {
			out = append(out, who)
		}
	}
	// The plain layout has a size limit, and the text itself is always complete.
	if n := len(out) - 10; n > 0 {
		return fmt.Sprintf("%s e mais %d", strings.Join(out[:10], ", "), n)
	}
	return strings.Join(out, ", ")
}

// The proposal is already masked. The description comes from the engine, so
// it is labelled as such and always shown next to the actual action.
func Notice(label, proposal, request string, job, aid, minutes int64) string {
	return Text(View(label, proposal, request, job, aid, minutes))
}

// View separates what the owner reads: who asks, why, and the action.
func View(label, proposal, request string, job, aid, minutes int64) Event {
	p := base.Parse(proposal)
	view := Event{
		"title":   fmt.Sprintf("%s · Pedido #%d · Aprovação #%d", label, job, aid),
		"request": Line(request, 120),
		"foot":    fmt.Sprintf("Expira em %s. Também aceita autorizar #%d #%d ou negar #%d #%d.", ttlText(minutes), job, aid, job, aid),
	}
	if p.Str("target") != "" && p.Str("text") != "" && p["input"] == nil {
		_, body := MessageNotice(p)
		view["info"], view["code"], _ = strings.Cut(body, "\n\n")
		if id := p.Str("person"); personMention.MatchString("<@" + id + ">") {
			// The mention replaces the name and the ID of the first line.
			view["to"] = "<@" + id + ">"
			_, view["info"], _ = strings.Cut(view.Str("info"), "\n")
		}
		// The text below is literal, so the people in it are named apart.
		view["tags"] = mentioned(p.Str("text"))
		return view
	}
	in := base.Map(p["input"])
	first := func(values ...string) string {
		for _, v := range values {
			if strings.TrimSpace(v) != "" {
				return v
			}
		}
		return ""
	}
	action := first(in.Str("command"), p.Str("command"), in.Str("file_path"), in.Str("notebook_path"), in.Str("url"))
	if in.Str("command") == "" && in.Str("file_path") != "" {
		action += activity.FilePreview(in)
	}
	if changes := base.Items(p["changes"]); action == "" && len(changes) > 0 {
		var paths []string
		for _, c := range changes {
			paths = append(paths, c.Str("path"))
		}
		action = strings.Join(paths, "\n")
	}
	if action == "" {
		action = base.JSON(in)
	}
	if r := []rune(action); len(r) > 900 {
		action, view["cut"] = string(r[:900]), fmt.Sprintf("[+%d caracteres, veja no painel]", len(r)-900)
	}
	view["why"], view["code"] = Line(first(in.Str("description"), p.Str("reason")), 200), action
	return view
}

// Text is the plain version, used by notifications and as a fallback.
func Text(v Event) string {
	out := v.Str("title")
	if v.Str("lead") != "" {
		out = v.Str("lead") + "\n" + out
	}
	if v.Str("request") != "" {
		out += "\nPedido: " + v.Str("request")
	}
	if v.Str("why") != "" {
		out += "\nMotivo, segundo o motor: " + v.Str("why")
	}
	if v.Str("to") != "" {
		out += "\nPara: " + v.Str("to")
	}
	if v.Str("info") != "" {
		out += "\n" + v.Str("info")
	}
	if v.Str("tags") != "" {
		out += "\nMarca no texto: " + v.Str("tags")
	}
	out += "\n\n" + v.Str("code")
	if v.Str("cut") != "" {
		out += "\n" + v.Str("cut")
	}
	if v.Str("foot") != "" {
		out += "\n\n" + v.Str("foot")
	}
	return out
}

// Block uses rich text because its content is literal: nothing in a
// command can close the code block, mention someone or become a link. Only the
// lines around it name people.
func Block(v Event) Event {
	text := func(s string, style string) Event {
		e := Event{"type": "text", "text": s}
		if style != "" {
			e["style"] = Event{style: true}
		}
		return e
	}
	line := func(parts ...Event) Event { return Event{"type": "rich_text_section", "elements": parts} }
	out := []Event{}
	if v.Str("lead") != "" {
		out = append(out, line(People(v.Str("lead")+"\n", "")...))
	}
	title := line(text(v.Str("title")+"\n", "bold"))
	if v.Str("ping") != "" {
		// Without a mention, Slack may not notify a reply in a thread.
		title = line(Event{"type": "user", "user_id": v.Str("ping")}, text(" "+v.Str("title")+"\n", "bold"))
	}
	out = append(out, title)
	for _, f := range [][2]string{{"request", "Pedido: "}, {"why", "Motivo, segundo o motor: "}, {"to", "Para: "}, {"info", ""}, {"tags", "Marca no texto: "}} {
		if v.Str(f[0]) == "" {
			continue
		}
		parts := People(v.Str(f[0])+"\n", "")
		if f[0] == "info" {
			// It may carry a name someone chose. Only "to" says who receives.
			parts = []Event{text(v.Str("info")+"\n", "")}
		}
		if f[1] != "" {
			parts = append([]Event{text(f[1], "bold")}, parts...)
		}
		out = append(out, line(parts...))
	}
	if strings.TrimSpace(v.Str("code")) != "" {
		out = append(out, Event{"type": "rich_text_preformatted", "elements": []Event{text(v.Str("code"), "")}})
	}
	if v.Str("cut") != "" {
		out = append(out, line(text(v.Str("cut")+"\n", "italic")))
	}
	if v.Str("foot") != "" {
		out = append(out, line(text(v.Str("foot"), "italic")))
	}
	return Event{"type": "rich_text", "elements": out}
}
