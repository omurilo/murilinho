package main

import (
	"encoding/json"
	"net/url"
	"regexp"
	"strings"
)

// Independent investigations use a separate, read-only provider session.
var investigation = regexp.MustCompile(`^(?:em paralelo|em background|outra coisa|independente disso)[ ,:]+(?:investiga|pesquisa|analisa|busca|procura|consulta|confere|verifica|qual|quanto|quem|onde|como)\s+\S`)
var depends = regexp.MustCompile(`\b(depois|quando|aguarda|terminar|isso|disso|desse|dessa|dele|dela|mesmo|mesma|acima|aprova|autoriza|envia|manda|faz|altera|aplica|deploy|merge|remove|apaga|cria|executa|publica|atualiza|corrige|resolve|edita|roda|revoga|nega)\b`)
var independentRead = regexp.MustCompile(`^(?:em paralelo|em background|outra coisa|independente disso)[ ,:]+(?:consulta|verifica|confere) (?:a )?fila do murilinho[?.!]?$`)

func (e Event) independent() bool {
	if e.str("kind") != "request" || e.str("user") != owner || e.has("files") || e.has("attachments") || e.has("_review_resume") || e.has("_auto_resume_authorization_id") {
		return false
	}
	text := strings.ToLower(strings.TrimSpace(mention.ReplaceAllString(e.str("text"), "")))
	return ownerHome(e.str("channel")) && (independentRead.MatchString(text) || (investigation.MatchString(text) && !depends.MatchString(strings.TrimPrefix(text, "independente disso"))))
}

var owner = "UOWNER"
var botDM = "DBOTDM"
var selfDM = "DSELF"

var mention = regexp.MustCompile("<@UBOT([|][^>]+)?>")
var prefix = regexp.MustCompile("^<@[^>]+> *")
var motorCmd = regexp.MustCompile("^/?(motor|usar)[[:space:]]+(codex|claude|status)$")

type Event map[string]any

func (e Event) str(k string) string { v, _ := e[k].(string); return v }
func (e Event) has(k string) bool {
	switch v := e[k].(type) {
	case nil:
		return false
	case string:
		return v != ""
	case bool:
		return v
	case []any:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	case float64:
		return v != 0
	}
	return true
}
func parseEvent(b []byte) (Event, bool) {
	var e Event
	if json.Unmarshal(b, &e) != nil || e.str("channel") == "" || e.str("ts") == "" {
		return nil, false
	}
	switch e.str("kind") {
	case "request", "bot_dm", "bot_mention", "mention", "incoming":
		return e, true
	}
	return nil, false
}
func (e Event) key() string { return e.str("kind") + ":" + e.str("channel") + ":" + e.str("ts") }
func (e Event) thread() string {
	if t := e.str("thread_ts"); t != "" {
		return t
	}
	if u, err := url.Parse(e.str("permalink")); err == nil {
		if t := u.Query().Get("thread_ts"); t != "" {
			return t
		}
	}
	return e.str("ts")
}
func (e Event) conversation() string { return e.str("channel") + ":" + e.thread() }
func (e Event) destination() (string, string) {
	if e.str("kind") == "system_notice" && e.has("approver") {
		// Written only by the controller, for a reader's own request.
		return e.str("channel"), e.str("thread_ts")
	}
	if e.str("kind") == "system_notice" || e.str("channel") == selfDM {
		if ch := e.str("channel"); ch != "" && ch != botDM && ch == workChannel() {
			return ch, e.str("thread_ts")
		}
		if e.str("kind") == "system_notice" && e.str("channel") == botDM {
			return botDM, e.str("thread_ts")
		}
		return botDM, ""
	}
	if e.str("kind") == "incoming" || e.str("kind") == "mention" {
		return botDM, e.str("mirror_thread_ts")
	}
	if e.ownerPresent() && strings.HasPrefix(e.str("channel"), "D") {
		// The bot is not part of a DM between two people: it answers in its own DM with the person.
		return e.str("user"), ""
	}
	return e.str("channel"), e.thread()
}

// ownerPresent reports a mention of the bot in a DM the owner is part of. The
// owner is watching that conversation, so the bot works under the owner's rules
// instead of the guest ones.
func (e Event) ownerPresent() bool {
	return e.str("kind") == "bot_mention" && e["_owner_dm"] == true && slackID.MatchString(e.str("user")) && e.str("user") != owner && e.str("user") != botUser && !e.has("bot_id") && !e.has("bot")
}

// Exact commands also work in a thread where the owner addressed the bot.
// Free text there still needs a mention.
func (e Event) threadCommand() bool {
	if e.str("via") != "bot_thread" || !slackOwnerRequest(e) || e.has("files") || e.has("attachments") {
		return false
	}
	key, _ := matchCommand(strings.ToLower(strings.TrimSpace(e.str("text"))))
	return key != ""
}
func (e Event) decision() (string, string) {
	k, c, t := e.str("kind"), e.str("channel"), e.str("text")
	if k == "request" && e.str("user") != owner {
		return "ignore", "untrusted_request"
	}
	if k == "incoming" || k == "mention" {
		return "ignore", "personal_event"
	}
	if e.has("bot_id") || e.has("bot") {
		return "ignore", "automated_message"
	}
	if k != "bot_dm" && !(ownerHome(c) && k == "request") && !e.threadCommand() && !(mention.MatchString(t) && (k == "request" || k == "bot_mention")) {
		return "ignore", "not_addressed_to_bot"
	}
	if k == "bot_mention" && strings.HasPrefix(c, "D") && !e.ownerPresent() {
		return "ignore", "personal_dm_without_owner_request"
	}
	if e.has("files") || e.has("attachments") {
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
func (e Event) motorChoice() string {
	if a, _ := e.decision(); a == "ignore" || e.str("kind") != "request" {
		return ""
	}
	key, m := matchCommand(strings.TrimSpace(prefix.ReplaceAllString(strings.ToLower(strings.TrimSpace(e.str("text"))), "")))
	if key == "engine" {
		return m[2]
	}
	return ""
}
