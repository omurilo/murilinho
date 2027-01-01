package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"murilinho/internal/base"
)

type limitReader func(context.Context, string, []string) Event

func percent(v any) (float64, bool) {
	var n float64
	switch x := v.(type) {
	case float64:
		n = x
	case int:
		n = float64(x)
	case json.Number:
		var err error
		n, err = x.Float64()
		if err != nil {
			return 0, false
		}
	default:
		return 0, false
	}
	return n, n >= 0 && !math.IsNaN(n) && !math.IsInf(n, 0)
}
func quotaLabel(minutes int) string {
	switch {
	case minutes <= 0:
		return "Janela"
	case minutes == 10080:
		return "Semanal"
	case minutes == 1440:
		return "Diária"
	case minutes%60 == 0:
		return fmt.Sprintf("%d h", minutes/60)
	default:
		return fmt.Sprintf("%d min", minutes)
	}
}
func quotaText(motor string, result Event, pauses []string, now time.Time) string {
	lines := []string{"Cota do " + motor}
	if motor == "codex" {
		selected := codexWindows(result)
		for _, key := range []string{"primary", "secondary"} {
			w := base.Map(selected[key])
			used, ok := percent(w["usedPercent"])
			if !ok {
				continue
			}
			reset := providerNumber(w["resetsAt"])
			if reset > 0 && int64(reset) <= now.Unix() {
				continue
			}
			label := quotaLabel(providerNumber(w["windowDurationMins"]))
			balance := strconv.FormatFloat(max(0, 100-used), 'f', 2, 64)
			balance = strings.ReplaceAll(strings.TrimRight(strings.TrimRight(balance, "0"), "."), ".", ",")
			line := fmt.Sprintf("%s · %s%% restantes", label, balance)
			if reset > 0 {
				line += " · renova em " + time.Unix(int64(reset), 0).In(now.Location()).Format("02/01 às 15h04 MST")
			}
			lines = append(lines, line)
		}
		if result["ordinaryUsageAllowed"] == false {
			lines = append(lines, "Uso normal indisponível segundo o provedor.")
		}
	} else if motor == "claude" {
		lines = append(lines, usageLines(result, now)...)
	}
	if len(lines) == 1 {
		lines = append(lines, "Saldo indisponível no momento. Tente novamente em alguns minutos.")
	}
	for _, p := range pauses {
		if strings.HasPrefix(p, motor+":") {
			lines = append(lines, p)
		}
	}
	return strings.Join(lines, "\n")
}

func quotaStatus(ctx context.Context, db *sql.DB, root, motor string, read limitReader) (string, error) {
	var summary Summary
	if err := transaction(db, func(tx *sql.Tx) error { var err error; summary, err = status(tx); return err }); err != nil {
		return "", err
	}
	zone, err := time.LoadLocation("America/Sao_Paulo")
	if err != nil {
		return "", err
	}
	now := time.Now().In(zone)
	if motor != "" && motor != "claude" && motor != "codex" {
		return "", fmt.Errorf("use quota [claude|codex]")
	}
	var parts []string
	if motor != "codex" {
		refreshClaude(ctx, db, root, read)
		now = time.Now().In(zone)
		parts = append(parts, quotaText("claude", claudeWindows(db, now), summary.Pauses, now)+claudeActivity(db, now))
	}
	if motor != "claude" {
		parts = append(parts, quotaText("codex", read(ctx, root, []string{"codex", "app-server", "--stdio"}), summary.Pauses, now))
	}
	return strings.Join(parts, "\n\n"), nil
}

// A single background loop serves pending local requests without holding a
// database lock during provider I/O. Unfinished reads are safe to repeat.
func (r Runtime) completeQuota(ctx context.Context, read limitReader) error {
	var id int64
	var raw string
	err := r.DB.QueryRow("SELECT id,event FROM jobs WHERE status='local_quota' ORDER BY id LIMIT 1").Scan(&id, &raw)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	body := "Consulte a cota na DM do bot."
	if e, ok := parseEvent([]byte(raw)); ok && slackOwnerRequest(e) && ownerHome(e.Str("channel")) {
		motor := ""
		if _, m := matchCommand(strings.ToLower(strings.TrimSpace(prefix.ReplaceAllString(strings.TrimSpace(e.Str("text")), "")))); len(m) > 1 {
			motor = m[1]
		}
		body, err = quotaStatus(ctx, r.DB, r.Root, motor, read)
		if err != nil {
			return err
		}
	}
	_, err = r.DB.ExecContext(ctx, "UPDATE jobs SET status='ready',response=?,updated=? WHERE id=? AND status='local_quota'", body, unixNow(), id)
	return err
}
