package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"murilinho/internal/base"
)

func TestDirectUsage(t *testing.T) {
	now := time.Date(2026, 12, 31, 23, 0, 0, 0, time.UTC)
	raw := base.JSON(Event{"subtype": "success", "num_turns": 0, "total_cost_usd": 0, "result": `Current session: 32% used · 1h 24m of 5h · resets Jan 1 at 2:40am (UTC)
Current week (all models): 69% used · day 7 of 7 · resets Jan 1 at 5pm (America/Sao_Paulo)
Current week (Fable): 84% used · resets Jan 1 at 5pm (America/Sao_Paulo)
Current week (Sonnet): 101% used · resets Jan 1 at 5pm (UTC)
Current week (Opus): 88% used · resets Dec 31 at 10pm (UTC)
private-project 42%`})
	got := parseDirectUsage([]byte(raw), now)
	if len(got) != 3 || obj(got["seven_day_fable"])["used_percentage"] != float64(84) || obj(got["seven_day"])["resets_at"] != int(time.Date(2027, 1, 1, 20, 0, 0, 0, time.UTC).Unix()) || strings.Contains(base.JSON(got), "private") {
		t.Fatal(got)
	}
	for _, bad := range []string{strings.ReplaceAll(raw, ":0", ":1"), "{}", raw + "!"} {
		if len(parseDirectUsage([]byte(bad), now)) != 0 {
			t.Fatal("accepted invalid response")
		}
	}
}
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
