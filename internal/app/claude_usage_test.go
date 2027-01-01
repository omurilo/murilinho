package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"murilinho/internal/base"
)

func TestDirectQuotaHome(t *testing.T) {
	db, root, _ := panelFixture(t)
	reads := 0
	read := func(_ context.Context, _ string, args []string) Event {
		if args[0] != "claude" {
			return nil
		}
		reads++
		return Event{"seven_day_fable": Event{"used_percentage": 84, "resets_at": int(time.Now().Unix() + 300)}}
	}
	ctx := context.Background()
	if _, err := quotaStatus(ctx, db, root, "codex", read); err != nil || reads != 0 {
		t.Fatal(err, reads)
	}
	s, err := quotaStatus(ctx, db, root, "claude", read)
	if err != nil || !strings.Contains(s, "Semanal Fable · 84.0% usados") {
		t.Fatal(err, s)
	}
	v, err := homeView(ctx, db, root, read)
	if err != nil || !strings.Contains(base.JSON(v), "16.0% restantes") || reads != 1 {
		t.Fatal(err, reads)
	}
}
