package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"murilinho/internal/event"
	"murilinho/internal/slack"
)

// slackFake answers as Slack. Closed, it behaves like a Mac without network.
type slackFake struct {
	posts   int
	history []Event
	drop    bool // accept the message and lose the answer
	refuse  string
}

func (f *slackFake) serve(t *testing.T, root string) *httptest.Server {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, "bot_token"), []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	old := slack.API
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		reply := Event{"ok": true, "ts": "9.9"}
		switch filepath.Base(q.URL.Path) {
		case "chat.postMessage":
			f.posts++
			if f.refuse != "" {
				reply = Event{"ok": false, "error": f.refuse}
			} else {
				f.history = append(f.history, Event{"user": event.BotUser, "ts": slack.Stamp(time.Now()), "text": q.FormValue("text")})
			}
			if f.drop {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
		case "conversations.history", "conversations.replies":
			reply["messages"] = f.history
		}
		_ = json.NewEncoder(w).Encode(reply)
	}))
	slack.API = srv.URL + "/"
	t.Cleanup(func() { slack.API = old; srv.Close() })
	return srv
}

func noticeCase(t *testing.T) (*renewCase, slack.Client, func() string) {
	t.Helper()
	c := renewFixture(t, false)
	s := slack.Client{Root: c.r.Root}
	return c, s, func() string {
		t.Helper()
		if _, err := c.db.Exec("UPDATE review_notifications SET not_before=min(not_before,1)"); err != nil {
			t.Fatal(err)
		}
		if err := c.r.notify(context.Background(), s); err != nil {
			t.Fatal(err)
		}
		var status string
		if err := c.db.QueryRow("SELECT status FROM review_notifications").Scan(&status); err != nil {
			t.Fatal(err)
		}
		return status
	}
}

func TestNoticeWaitsForNetwork(t *testing.T) {
	c, s, step := noticeCase(t)
	f := &slackFake{}
	f.serve(t, c.r.Root).Close()
	if _, err := s.Call(context.Background(), "auth.test", nil); !errors.Is(err, slack.ErrOffline) {
		t.Fatal(err)
	}
	for range 10 {
		if got := step(); got != "pending" {
			t.Fatal(got)
		}
	}
	f.serve(t, c.r.Root)
	if got := step(); got != "done" || f.posts != 1 {
		t.Fatal(got, f.posts)
	}
}

func TestNoticeUncertainIsChecked(t *testing.T) {
	for _, arrived := range []bool{true, false} {
		c, _, step := noticeCase(t)
		f := &slackFake{drop: true}
		f.serve(t, c.r.Root)
		if got := step(); got != "uncertain" || f.posts != 1 {
			t.Fatal(got, f.posts)
		}
		f.drop = false
		want := 1
		if !arrived {
			f.history, want = nil, 2
		}
		if got := step(); got != "done" || f.posts != want {
			t.Fatal(arrived, got, f.posts)
		}
		step()
		if f.posts != want {
			t.Fatal("sent again")
		}
	}
}

func TestNoticeStops(t *testing.T) {
	c, _, step := noticeCase(t)
	f := &slackFake{refuse: "channel_not_found"}
	f.serve(t, c.r.Root)
	step()
	if got := step(); got != "unconfirmed" || f.posts != 1 {
		t.Fatal("a refusal must be final", got, f.posts)
	}
	// Resumed while offline: the late notice no longer makes sense.
	c, _, step = noticeCase(t)
	f = &slackFake{}
	f.serve(t, c.r.Root)
	if _, err := c.db.Exec("UPDATE review_notifications SET status='uncertain'; UPDATE jobs SET status='running' WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	if got := step(); got != "uncertain" || f.posts != 0 {
		t.Fatal(got, f.posts)
	}
}

// The Mac slept through the whole expiry: the button must still show up.
func TestLapseWaitsForNetwork(t *testing.T) {
	c := renewFixture(t, true)
	try := func() {
		t.Helper()
		if _, err := c.db.Exec("UPDATE jobs SET event=json_remove(event,'$._lapse_after') WHERE kind='system_notice'"); err != nil {
			t.Fatal(err)
		}
		if err := c.r.lapse(context.Background(), c.api); err != nil {
			t.Fatal(err)
		}
	}
	for _, c.fail = range []error{slack.ErrOffline, errors.New("slack:network"), &slack.Problem{Code: "ratelimited", Delay: time.Minute}} {
		for range lapseTries + 2 {
			try()
		}
	}
	c.fail = nil
	try()
	seen := len(c.updates)
	try()
	if seen != 3*(lapseTries+2)+1 || len(c.updates) != seen || c.count(t, "SELECT count(*) FROM review_notifications") != 0 {
		t.Fatal(seen, len(c.updates))
	}
	if r := approvalClick(context.Background(), c.db, renewPayload(nil)); r == nil {
		t.Fatal("the button does not work")
	}
}

func TestDeliveryWaitsForNetwork(t *testing.T) {
	for _, offline := range []bool{true, false} {
		c := renewFixture(t, true)
		if _, err := c.db.Exec("UPDATE jobs SET status='ready',response='oi' WHERE id=1"); err != nil {
			t.Fatal(err)
		}
		fail, want := errors.New("slack:network"), "delivery_uncertain"
		if offline {
			fail, want = slack.ErrOffline, "ready"
		}
		now := time.Now()
		if _, err := deliverOne(context.Background(), c.db, func(context.Context, slack.Post) (slack.Receipt, error) { return slack.Receipt{}, fail }, func() time.Time { return now }); err != nil {
			t.Fatal(err)
		}
		if got, _ := c.job(t); got != want {
			t.Fatal(offline, got)
		}
		sent, err := deliverOne(context.Background(), c.db, func(context.Context, slack.Post) (slack.Receipt, error) {
			return slack.Receipt{OK: true, TS: "1.1"}, nil
		}, func() time.Time { return now.Add(time.Minute) })
		if err != nil || sent != offline {
			t.Fatal(offline, sent, err)
		}
	}
}
