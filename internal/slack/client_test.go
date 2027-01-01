package slack

import (
	"context"
	"net/http"
	"testing"
	"time"
)

func TestSlackNoUserSend(t *testing.T) {
	_, err := (Client{Root: t.TempDir()}).UserRead(context.Background(), "chat.postMessage", nil)
	if err == nil || err.Error() != "slack:read_only" {
		t.Fatal(err)
	}
}

func TestSlackConfirmedRateLimit(t *testing.T) {
	calls := 0
	api := func(ctx context.Context, who, method string, p map[string]any) (Event, error) {
		calls++
		if who != "bot_token" || method != "chat.postMessage" || p["thread_ts"] != "1" || p["client_msg_id"] != "event" {
			t.Fatal(p)
		}
		return decode(&http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"17"}}})
	}
	rec, err := Send(context.Background(), api, Post{Channel: "DBOTDM", Thread: "1", ClientID: "event", Text: "teste"})
	if err != nil || !rec.RateLimited || rec.RetryAfter != 17*time.Second || calls != 1 {
		t.Fatal(rec, err, calls)
	}
}
