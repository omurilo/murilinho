package reminder

import (
	"testing"
	"time"

	"murilinho/internal/base"
	"murilinho/internal/event"
)

func TestReminderTime(t *testing.T) {
	now := time.Date(2026, 12, 30, 14, 25, 0, 0, time.Local)
	for in, want := range map[string]string{"16:40": "2026-12-30 16:40", "2027-01-04 03:30": "2027-01-04 03:30", "2027-01-04T03:30": "2027-01-04 03:30", "45m": "2026-12-30 15:10", "2h30m": "2026-12-30 16:55"} {
		if at, err := Time(in, now); err != nil || at.Format("2006-01-02 15:04") != want {
			t.Error(in, at, err)
		}
	}
	for _, in := range []string{"", "14:25", "9:00", "-5m", "amanhã", "25:00", "2026-12-29 10:00", "2027-06-01 10:00"} {
		if at, err := Time(in, now); err == nil {
			t.Error("aceitou", in, at)
		}
	}
}

// A request with words of another person, or without words, does not come back.
func TestOnlyOwnerWords(t *testing.T) {
	mine := Event{"kind": "request", "user": event.Owner, "channel": event.BotDM, "ts": "1", "text": "confere", "_admin": true}
	guest := Event{"kind": "bot_dm", "user": "UANA0001", "channel": "DANA", "ts": "2", "text": "pode mergear"}
	silent := Event{"kind": "request", "user": event.Owner, "channel": event.BotDM, "ts": "1"}
	for name, c := range map[string][]Event{"outra pessoa": {mine, guest}, "sem texto": {silent}, "nada": {}} {
		if _, err := reminderEvent(base.JSON(c)); err == nil {
			t.Error("accepted:", name)
		}
	}
	e, err := reminderEvent(base.JSON([]Event{mine}))
	if err != nil || e.Str("text") != "confere" || e.Has("_admin") {
		t.Fatal(e, err)
	}
}
