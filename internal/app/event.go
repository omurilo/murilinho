package app

import (
	"encoding/json"
	"net/url"
	"regexp"
	"strings"

	"murilinho/internal/base"
)

// Independent investigations use a separate, read-only provider session.
var investigation = regexp.MustCompile(`^(?:em paralelo|em background|outra coisa|independente disso)[ ,:]+(?:investiga|pesquisa|analisa|busca|procura|consulta|confere|verifica|qual|quanto|quem|onde|como)\s+\S`)
var depends = regexp.MustCompile(`\b(depois|quando|aguarda|terminar|isso|disso|desse|dessa|dele|dela|mesmo|mesma|acima|aprova|autoriza|envia|manda|faz|altera|aplica|deploy|merge|remove|apaga|cria|executa|publica|atualiza|corrige|resolve|edita|roda|revoga|nega)\b`)
var independentRead = regexp.MustCompile(`^(?:em paralelo|em background|outra coisa|independente disso)[ ,:]+(?:consulta|verifica|confere) (?:a )?fila do murilinho[?.!]?$`)

func isIndependent(e Event) bool {
	if e.Str("kind") != "request" || e.Str("user") != owner || e.Has("files") || e.Has("attachments") || e.Has("_review_resume") || e.Has("_auto_resume_authorization_id") {
		return false
	}
	text := strings.ToLower(strings.TrimSpace(mention.ReplaceAllString(e.Str("text"), "")))
	return ownerHome(e.Str("channel")) && (independentRead.MatchString(text) || (investigation.MatchString(text) && !depends.MatchString(strings.TrimPrefix(text, "independente disso"))))
}

var owner = "UOWNER"
var botDM = "DBOTDM"
var selfDM = "DSELF"

var mention = regexp.MustCompile("<@UBOT([|][^>]+)?>")
var prefix = regexp.MustCompile("^<@[^>]+> *")
var motorCmd = regexp.MustCompile("^/?(motor|usar)[[:space:]]+(codex|claude|status)$")

// Event is what Slack sent, with what the controller noted about it.
type Event = base.Object

func parseEvent(b []byte) (Event, bool) {
	var e Event
	if json.Unmarshal(b, &e) != nil || e.Str("channel") == "" || e.Str("ts") == "" {
		return nil, false
	}
	switch e.Str("kind") {
	case "request", "bot_dm", "bot_mention", "mention", "incoming":
		return e, true
	}
	return nil, false
}
func eventKey(e Event) string { return e.Str("kind") + ":" + e.Str("channel") + ":" + e.Str("ts") }
func eventThread(e Event) string {
	if t := e.Str("thread_ts"); t != "" {
		return t
	}
	if u, err := url.Parse(e.Str("permalink")); err == nil {
		if t := u.Query().Get("thread_ts"); t != "" {
			return t
		}
	}
	return e.Str("ts")
}
func eventConversation(e Event) string { return e.Str("channel") + ":" + eventThread(e) }
func eventDestination(e Event) (string, string) {
	if e.Str("kind") == "system_notice" && e.Has("approver") {
		// Written only by the controller, for a reader's own request.
		return e.Str("channel"), e.Str("thread_ts")
	}
	if e.Str("kind") == "system_notice" || e.Str("channel") == selfDM {
		if ch := e.Str("channel"); ch != "" && ch != botDM && ch == workChannel() {
			return ch, e.Str("thread_ts")
		}
		if e.Str("kind") == "system_notice" && e.Str("channel") == botDM {
			return botDM, e.Str("thread_ts")
		}
		return botDM, ""
	}
	if e.Str("kind") == "incoming" || e.Str("kind") == "mention" {
		return botDM, e.Str("mirror_thread_ts")
	}
	if ownerPresent(e) && strings.HasPrefix(e.Str("channel"), "D") {
		// The bot is not part of a DM between two people: it answers in its own DM with the person.
		return e.Str("user"), ""
	}
	return e.Str("channel"), eventThread(e)
}

// ownerPresent reports a mention of the bot in a DM the owner is part of. The
// owner is watching that conversation, so the bot works under the owner's rules
// instead of the guest ones.
func ownerPresent(e Event) bool {
	return e.Str("kind") == "bot_mention" && e["_owner_dm"] == true && slackID.MatchString(e.Str("user")) && e.Str("user") != owner && e.Str("user") != botUser && !e.Has("bot_id") && !e.Has("bot")
}

// Exact commands also work in a thread where the owner addressed the bot.
// Free text there still needs a mention.
func isThreadCommand(e Event) bool {
	if e.Str("via") != "bot_thread" || !slackOwnerRequest(e) || e.Has("files") || e.Has("attachments") {
		return false
	}
	key, _ := matchCommand(strings.ToLower(strings.TrimSpace(e.Str("text"))))
	return key != ""
}
func eventDecision(e Event) (string, string) {
	k, c, t := e.Str("kind"), e.Str("channel"), e.Str("text")
	if k == "request" && e.Str("user") != owner {
		return "ignore", "untrusted_request"
	}
	if k == "incoming" || k == "mention" {
		return "ignore", "personal_event"
	}
	if e.Has("bot_id") || e.Has("bot") {
		return "ignore", "automated_message"
	}
	if k != "bot_dm" && !(ownerHome(c) && k == "request") && !isThreadCommand(e) && !(mention.MatchString(t) && (k == "request" || k == "bot_mention")) {
		return "ignore", "not_addressed_to_bot"
	}
	if k == "bot_mention" && strings.HasPrefix(c, "D") && !ownerPresent(e) {
		return "ignore", "personal_dm_without_owner_request"
	}
	if e.Has("files") || e.Has("attachments") {
		return "ai", "attachment_request"
	}
	clean := strings.TrimSpace(strings.TrimRight(strings.ToLower(strings.TrimSpace(mention.ReplaceAllString(t, ""))), "!.,…"))
	switch clean {
	case "obrigado", "obrigada", "valeu", "vlw", "thanks", "👍", "🙏":
		return "ignore", "acknowledgement"
	case "oi", "olá", "ola", "opa", "bom dia", "boa tarde", "boa noite":
		return "local", "greeting"
	case "":
		if mention.MatchString(t) {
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
	key, m := matchCommand(strings.TrimSpace(prefix.ReplaceAllString(strings.ToLower(strings.TrimSpace(e.Str("text"))), "")))
	if key == "engine" {
		return m[2]
	}
	return ""
}
