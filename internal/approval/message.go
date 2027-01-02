package approval

import (
	"fmt"
	"regexp"

	"murilinho/internal/slack"
)

// MessageMethod is the action of sending, editing or deleting a message.
const MessageMethod = "murilinho/message"

// Target is the form of a place a message may go to.
var Target = regexp.MustCompile("^[CGDUW][A-Z0-9]{5,}$")
var messageCrowd = regexp.MustCompile(`<!(channel|here|everyone|subteam)`)

// MessageNotice shows the complete text. Nothing is masked or cut here: the
// owner must read exactly what other people will receive.
func MessageNotice(p Event) (label, body string) {
	label = "Enviar mensagem"
	if p.Has("edit") {
		label = "Editar mensagem"
	}
	if p.Has("delete") {
		label = "APAGAR mensagem"
	}
	if p.Str("as") == "dono" {
		label += " · EM SEU NOME"
	} else {
		label += " · como bot"
	}
	if !p.Has("delete") && messageCrowd.MatchString(p.Str("text")) {
		label += " · ATENÇÃO: notifica um grupo"
	}
	target := p.Str("target")
	if p.Str("where") != "" {
		target = p.Str("where") + " (" + target + ")"
	}
	body = "Para: " + target
	switch {
	case p.Has("edit"), p.Has("delete"):
		body += "\nMensagem: " + p.Str("thread")
	case p.Str("thread") != "":
		body += "\nNa thread: " + p.Str("thread")
	}
	if p.Has("file") {
		body += fmt.Sprintf("\nAnexo: %s (%s)", p.Str("file"), fileSize(int64(slack.Time(p["size"]))))
	}
	return label, body + "\n\n" + p.Str("text")
}

func fileSize(n int64) string {
	if n < 1<<20 {
		return fmt.Sprintf("%d KB", max(1, n>>10))
	}
	return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
}

// MessageTarget lets Slack render the real name, even without read scopes.
func MessageTarget(p Event) string {
	for _, id := range []string{p.Str("person"), p.Str("target")} {
		if !Target.MatchString(id) {
			continue
		}
		switch id[0] {
		case 'U', 'W':
			return "Destino: <@" + id + ">"
		case 'C', 'G':
			return "Destino: <#" + id + ">"
		}
	}
	return ""
}
