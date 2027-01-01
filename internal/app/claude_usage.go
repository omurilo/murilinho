package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"murilinho/internal/base"
	"murilinho/internal/store"
)

var usageLabels = []struct{ key, label string }{
	{"five_hour", "5 h"}, {"seven_day", "Semanal"}, {"seven_day_opus", "Semanal Opus"}, {"seven_day_sonnet", "Semanal Sonnet"}, {"seven_day_fable", "Semanal Fable"}, {"spend_limit", "Gastos"},
}

// Only numeric measurements survive. Never store the status line or the SDK payload.
func recordUsage(tx *sql.Tx, windows Event, now int64) error {
	for _, k := range usageLabels {
		w := obj(windows[k.key])
		used, ok := base.Amount(w["used_percentage"])
		reset := base.Number(w["resets_at"])
		if !ok || used > 100 || int64(reset) <= now || int64(reset) > now+366*86400 {
			continue
		}
		if _, err := tx.Exec(`INSERT INTO claude_windows VALUES(?,?,?,?)
  ON CONFLICT(name) DO UPDATE SET used=excluded.used,reset=excluded.reset,sampled=excluded.sampled
  WHERE excluded.sampled>=sampled`, k.key, used, reset, now); err != nil {
			return err
		}
	}
	return nil
}

func recordRateEvent(tx *sql.Tx, info Event, now int64) error {
	fraction, ok := base.Amount(info["utilization"])
	if !ok || fraction > 1 {
		return nil
	}
	return recordUsage(tx, Event{info.Str("rateLimitType"): Event{"used_percentage": fraction * 100, "resets_at": info["resetsAt"]}}, now)
}

func importStatusLine(db *sql.DB, r io.Reader) error {
	var input struct {
		Limits Event `json:"rate_limits"`
	}
	if err := json.NewDecoder(io.LimitReader(r, 1<<20)).Decode(&input); err != nil {
		return fmt.Errorf("linha de status inválida")
	}
	return store.Tx(db, func(tx *sql.Tx) error { return recordUsage(tx, input.Limits, time.Now().Unix()) })
}

func claudeWindows(db *sql.DB, now time.Time) Event {
	rows, err := db.Query("SELECT name,used,reset,sampled FROM claude_windows WHERE reset>? AND sampled BETWEEN ? AND ?", now.Unix(), now.Add(-24*time.Hour).Unix(), now.Unix())
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := Event{}
	for rows.Next() {
		var name string
		var used float64
		var reset, sampled int
		if rows.Scan(&name, &used, &reset, &sampled) == nil {
			out[name] = Event{"used": used, "reset": reset, "sampled": sampled}
		}
	}
	return out
}

func usageLines(result Event, now time.Time) []string {
	var lines []string
	for _, k := range usageLabels {
		w := obj(result[k.key])
		used, ok := base.Amount(w["used"])
		reset, sampled := int64(base.Number(w["reset"])), int64(base.Number(w["sampled"]))
		if !ok || used > 100 || reset <= now.Unix() || sampled <= 0 {
			continue
		}
		local := func(t int64) string { return time.Unix(t, 0).In(now.Location()).Format("02/01 15h04") }
		lines = append(lines, fmt.Sprintf("%s · %.1f%% usados · %.1f%% restantes · renova %s · medição %s", k.label, used, 100-used, local(reset), local(sampled)))
	}
	if len(lines) == 0 {
		return []string{"Sem medição recente do Claude. Consulte /usage no Claude Code."}
	}
	return lines
}

// Report only successful, attributed runs. A CLI session cost is not an
// account balance. Do not sum overlapping session-level cost reports.
func claudeActivity(db *sql.DB, now time.Time) string {
	var n, input, output, cached int64
	var cost sql.NullInt64
	var finished float64
	err := db.QueryRow(`WITH recent AS (
 SELECT usage_json u,finished FROM job_runs r JOIN jobs j ON j.id=r.job_id
 WHERE j.motor='claude' AND finished>=? AND json_valid(usage_json) AND json_type(usage_json,'$.input_tokens')='integer')
 SELECT count(*),coalesce(sum(json_extract(u,'$.input_tokens')),0),coalesce(sum(json_extract(u,'$.output_tokens')),0),
 coalesce(sum(json_extract(u,'$.cached_input_tokens')),0),
 (SELECT json_extract(u,'$.cost_micro_usd') FROM recent ORDER BY finished DESC LIMIT 1),coalesce(max(finished),0) FROM recent`, now.Add(-24*time.Hour).Unix()).Scan(&n, &input, &output, &cached, &cost, &finished)
	if err != nil || n == 0 {
		return ""
	}
	text := fmt.Sprintf("\nMurilinho · últimas 24 h · %d execuções · tokens de entrada %d · cache %d · saída %d", n, input, cached, output)
	if cost.Valid {
		text += fmt.Sprintf("\nCusto da última sessão reportado pela CLI (%s) · US$ %.4f", time.Unix(int64(finished), 0).In(now.Location()).Format("02/01 15h04"), float64(cost.Int64)/1e6)
	}
	return text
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
		_ = store.Tx(db, func(tx *sql.Tx) error { return recordUsage(tx, windows, now) })
	}
}
