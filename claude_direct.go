package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var usageRow = regexp.MustCompile(`^Current (session|week(?: \((?:all models|Opus|Sonnet|Fable)\))?): ([0-9]{1,3}(?:\.[0-9]+)?)% used · (?:[^·]* · )?resets ([A-Z][a-z]{2} [0-9]{1,2} at [0-9]{1,2}(?::[0-9]{2})?[ap]m) \(([A-Za-z_]+(?:/[A-Za-z_+-]+)*)\)$`)

// Read only known rows. The rest may contain private project and tool names.
func parseDirectUsage(data []byte, now time.Time) Event {
	var response struct {
		Subtype string
		Error   bool     `json:"is_error"`
		Turns   *int     `json:"num_turns"`
		Cost    *float64 `json:"total_cost_usd"`
		Result  string
	}
	if json.Unmarshal(data, &response) != nil || response.Subtype != "success" || response.Error || response.Turns == nil || *response.Turns != 0 || response.Cost == nil || *response.Cost != 0 {
		return nil
	}
	windows := Event{}
	for _, line := range strings.Split(response.Result, "\n") {
		m := usageRow.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil {
			continue
		}
		key := map[string]string{"session": "five_hour", "week": "seven_day", "week (all models)": "seven_day", "week (Opus)": "seven_day_opus", "week (Sonnet)": "seven_day_sonnet", "week (Fable)": "seven_day_fable"}[m[1]]
		used, err := strconv.ParseFloat(m[2], 64)
		if err != nil || used > 100 || key == "" {
			continue
		}
		zone, err := time.LoadLocation(m[4])
		if err != nil {
			continue
		}
		layout := "2006 Jan 2 at 3pm"
		if strings.Contains(m[3], ":") {
			layout = "2006 Jan 2 at 3:04pm"
		}
		maxAge := 7*24*time.Hour + time.Hour
		if key == "five_hour" {
			maxAge = 5*time.Hour + time.Minute
		}
		year := now.In(zone).Year()
		for _, y := range []int{year, year + 1} {
			reset, err := time.ParseInLocation(layout, strconv.Itoa(y)+" "+m[3], zone)
			if err == nil && reset.After(now) && reset.Sub(now) <= maxAge {
				windows[key] = Event{"used_percentage": used, "resets_at": int(reset.Unix())}
				break
			}
		}
	}
	return windows
}

func directUsage(ctx context.Context, root string) Event {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if findEngine("claude") != nil {
		return nil
	}
	cmd := exec.CommandContext(ctx, "claude", "-p", "/usage", "--tools", "", "--no-session-persistence", "--output-format", "json", "--max-turns", "1", "--strict-mcp-config", "--mcp-config", `{"mcpServers":{}}`)
	cmd.Dir = root
	cmd.WaitDelay = time.Second
	data, err := cmd.Output()
	if err != nil {
		return nil
	}
	return parseDirectUsage(data, time.Now())
}

// Claim the refresh before spawning the CLI. No database lock during I/O.
// Concurrent Home refreshes and commands can still use the last good sample.
func refreshClaude(ctx context.Context, db *sql.DB, root string, read limitReader) {
	now := time.Now().Unix()
	result, err := db.ExecContext(ctx, `INSERT INTO config(key,value) VALUES('claude_usage_checked',?)
 ON CONFLICT(key) DO UPDATE SET value=excluded.value
 WHERE CAST(value AS INTEGER) NOT BETWEEN ? AND ?`, now, now-59, now)
	if err != nil {
		return
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return
	}
	windows := read(ctx, root, []string{"claude", "-p", "/usage"})
	if len(windows) > 0 {
		_ = transaction(db, func(tx *sql.Tx) error { return recordUsage(tx, windows, now) })
	}
}
