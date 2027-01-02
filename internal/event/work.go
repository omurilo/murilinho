package event

import (
	"database/sql"
	"regexp"
	"sync/atomic"
)

// ChannelID is the form of the id of a channel that may be the work channel.
var ChannelID = regexp.MustCompile("^[CG][A-Z0-9]{5,}$")
var workActive atomic.Value

// WorkChannel is where the owner may also give orders without a mention, or "".
func WorkChannel() string {
	v, _ := workActive.Load().(string)
	return v
}

// Room is the conversation of the panel. It exists only in this profile: no
// message of it goes to Slack, and only who logged in to the panel writes there.
const Room = "CPAINEL01"

// OwnerHome reports a place where the owner gives orders without a mention: the
// DM with the bot, the work channel or the conversation of the panel.
func OwnerHome(ch string) bool {
	return ch != "" && (ch == BotDM || ch == WorkChannel() || ch == Room)
}

// SetWorkChannel chooses the channel, or none.
func SetWorkChannel(id string) { workActive.Store(id) }

// RefreshWork reads the chosen channel again.
func RefreshWork(q interface {
	QueryRow(string, ...any) *sql.Row
}) error {
	var id string
	if err := q.QueryRow("SELECT coalesce((SELECT value FROM config WHERE key='work_channel'),'')").Scan(&id); err != nil {
		return err
	}
	if !ChannelID.MatchString(id) {
		id = ""
	}
	SetWorkChannel(id)
	return nil
}

// ApprovalPlace is the channel and thread of an approval.
//
// Approvals follow the request. Work started elsewhere goes to the work
// channel when there is one, because it is where the owner is watching.
func ApprovalPlace(origin Event) (string, string) {
	ch := origin.Str("channel")
	if ch == Room || ch != "" && ch != BotDM && ch == WorkChannel() {
		return ch, Thread(origin)
	}
	if ch != BotDM && WorkChannel() != "" {
		return WorkChannel(), ""
	}
	if ch == BotDM {
		return BotDM, Thread(origin)
	}
	return BotDM, ""
}
