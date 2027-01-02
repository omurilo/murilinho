// Package event answers the questions every part of the program asks about a
// Slack message: who sent it, whether that is the owner, which conversation it
// belongs to and where the answer goes. What the message wants is decided by
// internal/app.
//
// Authority always comes from the Slack identity of who wrote, never from the
// place where it was written.
package event

import (
	"encoding/json"
	"net/url"
	"strings"

	"murilinho/internal/base"
)

// Event is what Slack sent, with what the controller noted about it.
type Event = base.Object

// Parse reads one line of events.log. Unknown kinds are not events.
func Parse(b []byte) (Event, bool) {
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

// Key identifies a message, so that it is never handled twice.
func Key(e Event) string { return e.Str("kind") + ":" + e.Str("channel") + ":" + e.Str("ts") }

// Thread is the message that opened the thread, or the message itself.
func Thread(e Event) string {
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

// Conversation identifies a thread in a channel.
func Conversation(e Event) string { return e.Str("channel") + ":" + Thread(e) }

// Destination is the channel and thread where the answer goes.
func Destination(e Event) (string, string) {
	if e.Str("kind") == "system_notice" && e.Has("approver") {
		// Written only by the controller, for a reader's own request.
		return e.Str("channel"), e.Str("thread_ts")
	}
	if e.Str("kind") == "system_notice" || e.Str("channel") == SelfDM {
		if ch := e.Str("channel"); ch == Room || ch != "" && ch != BotDM && ch == WorkChannel() {
			return ch, e.Str("thread_ts")
		}
		if e.Str("kind") == "system_notice" && e.Str("channel") == BotDM {
			return BotDM, e.Str("thread_ts")
		}
		return BotDM, ""
	}
	if e.Str("kind") == "incoming" || e.Str("kind") == "mention" {
		return BotDM, e.Str("mirror_thread_ts")
	}
	if OwnerPresent(e) && strings.HasPrefix(e.Str("channel"), "D") {
		// The bot is not part of a DM between two people: it answers in its own DM with the person.
		return e.Str("user"), ""
	}
	return e.Str("channel"), Thread(e)
}

// OwnerPresent reports a mention of the bot in a DM the owner is part of. The
// owner is watching that conversation, so the bot works under the owner's rules
// instead of the guest ones.
func OwnerPresent(e Event) bool {
	return e.Str("kind") == "bot_mention" && e["_owner_dm"] == true && SlackID.MatchString(e.Str("user")) && e.Str("user") != Owner && e.Str("user") != BotUser && !e.Has("bot_id") && !e.Has("bot")
}

// FromOwner reports a message that the owner wrote as an order to the bot.
func FromOwner(e Event) bool {
	return Owner != "" && e.Str("kind") == "request" && e.Str("user") == Owner && !e.Has("bot_id") && !e.Has("bot")
}

// Personal reports an order of the owner inside a private conversation that is
// not the DM with the bot.
func Personal(e Event) bool {
	return FromOwner(e) && (strings.HasPrefix(e.Str("channel"), "D") || e["_personal_dm"] == true) && e.Str("channel") != BotDM
}

// OwnerDM reports a DM of the owner whose context is read with the owner's
// token after confirming the owner is part of it.
func OwnerDM(e Event) bool { return Personal(e) || OwnerPresent(e) }
