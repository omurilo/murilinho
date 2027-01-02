package app

import (
	"regexp"
	"strings"

	"murilinho/internal/event"
)

// Independent investigations use a separate, read-only provider session.
var investigation = regexp.MustCompile(`^(?:em paralelo|em background|outra coisa|independente disso)[ ,:]+(?:investiga|pesquisa|analisa|busca|procura|consulta|confere|verifica|qual|quanto|quem|onde|como)\s+\S`)
var depends = regexp.MustCompile(`\b(depois|quando|aguarda|terminar|isso|disso|desse|dessa|dele|dela|mesmo|mesma|acima|aprova|autoriza|envia|manda|faz|altera|aplica|deploy|merge|remove|apaga|cria|executa|publica|atualiza|corrige|resolve|edita|roda|revoga|nega)\b`)
var independentRead = regexp.MustCompile(`^(?:em paralelo|em background|outra coisa|independente disso)[ ,:]+(?:consulta|verifica|confere) (?:a )?fila do murilinho[?.!]?$`)

func isIndependent(e Event) bool {
	if e.Str("kind") != "request" || e.Str("user") != event.Owner || e.Has("files") || e.Has("attachments") || e.Has("_review_resume") || e.Has("_auto_resume_authorization_id") {
		return false
	}
	text := strings.ToLower(strings.TrimSpace(event.Mention.ReplaceAllString(e.Str("text"), "")))
	return event.OwnerHome(e.Str("channel")) && (independentRead.MatchString(text) || (investigation.MatchString(text) && !depends.MatchString(strings.TrimPrefix(text, "independente disso"))))
}

var motorCmd = regexp.MustCompile("^/?(motor|usar)[[:space:]]+(codex|claude|status)$")

// Exact commands also work in a thread where the owner addressed the bot.
// Free text there still needs a mention.
func isThreadCommand(e Event) bool {
	if e.Str("via") != "bot_thread" || !event.FromOwner(e) || e.Has("files") || e.Has("attachments") {
		return false
	}
	key, _ := matchCommand(strings.ToLower(strings.TrimSpace(e.Str("text"))))
	return key != ""
}
func eventDecision(e Event) (string, string) {
	k, c, t := e.Str("kind"), e.Str("channel"), e.Str("text")
	if k == "request" && e.Str("user") != event.Owner {
		return "ignore", "untrusted_request"
	}
	if k == "incoming" || k == "mention" {
		return "ignore", "personal_event"
	}
	if e.Has("bot_id") || e.Has("bot") {
		return "ignore", "automated_message"
	}
	if k != "bot_dm" && !(event.OwnerHome(c) && k == "request") && !isThreadCommand(e) && !(event.Mention.MatchString(t) && (k == "request" || k == "bot_mention")) {
		return "ignore", "not_addressed_to_bot"
	}
	if k == "bot_mention" && strings.HasPrefix(c, "D") && !event.OwnerPresent(e) {
		return "ignore", "personal_dm_without_owner_request"
	}
	if e.Has("files") || e.Has("attachments") {
		return "ai", "attachment_request"
	}
	clean := strings.TrimSpace(strings.TrimRight(strings.ToLower(strings.TrimSpace(event.Mention.ReplaceAllString(t, ""))), "!.,…"))
	switch clean {
	case "obrigado", "obrigada", "valeu", "vlw", "thanks", "👍", "🙏":
		return "ignore", "acknowledgement"
	case "oi", "olá", "ola", "opa", "bom dia", "boa tarde", "boa noite":
		return "local", "greeting"
	case "":
		if event.Mention.MatchString(t) {
			return "local", "mention_only"
		}
		return "ignore", "empty"
	}
	return "ai", "addressed_request"
}
func motorChoice(e Event) string {
	if a, _ := eventDecision(e); a == "ignore" || e.Str("kind") != "request" {
		return ""
	}
	key, m := matchCommand(strings.TrimSpace(event.LeadingMention.ReplaceAllString(strings.ToLower(strings.TrimSpace(e.Str("text"))), "")))
	if key == "engine" {
		return m[2]
	}
	return ""
}
