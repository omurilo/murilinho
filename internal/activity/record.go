package activity

import (
	"database/sql"

	"murilinho/internal/rules"
	"murilinho/internal/store"
)

// Say keeps a message that the engine wrote while working.
func Say(tx *sql.Tx, job int64, text string) error {
	if text == "" {
		return nil
	}
	_, err := tx.Exec("INSERT INTO progress(job_id,at,kind,label) VALUES(?,?,'message',?)", job, store.Now(), Text(text, 4000))
	return err
}

// Record keeps the start or the result of a step, without credentials.
func Record(tx *sql.Tx, job, run int64, item Event, complete bool) error {
	kind := item.Str("type")
	id := item.Str("id")
	now := store.Now()
	if kind == "tool_result" {
		id = item.Str("tool_use_id")
	}
	if id == "" {
		return nil
	}
	state := "running"
	if complete {
		state = "completed"
		if item.Str("status") == "failed" || item.Has("is_error") || item.Has("exit_code") {
			state = "failed"
		}
	}
	op := stepTitle(item)
	known := true
	if kind == "tool_result" {
		err := tx.QueryRow("SELECT operation FROM execution_steps WHERE run_id=? AND provider_id=?", run, id).Scan(&op)
		if known = err == nil; !known {
			if err != sql.ErrNoRows {
				return err
			}
			op = "Resultado de ferramenta"
		}
	}
	if _, err := tx.Exec(`INSERT INTO execution_steps(job_id,run_id,provider_id,tool,operation,status,exit_code,may_mutate,first_seen,updated)
 VALUES(?,?,?,?,?,?,?,?,?,?) ON CONFLICT(run_id,provider_id) DO UPDATE SET status=excluded.status,exit_code=excluded.exit_code,updated=excluded.updated`, job, run, id, kind, op, state, item["exit_code"], kind != "web_search", now, now); err != nil {
		return err
	}
	raw, masked := stepInput(item)
	input, hidIn, cutIn := recordPart(raw, recordInput)
	output, hidOut, cutOut := recordPart(stepOutput(item), recordOutput)
	note := ""
	switch {
	case !known:
		note = OrphanNote
	case rules.RecordsSecret(item):
		note = SecretNote
	}
	if note != "" {
		output = ""
	}
	// The result of a tool arrives without its command, so the note left by the
	// command decides whether that output may be kept.
	if _, err := tx.Exec(`INSERT INTO execution_payloads(run_id,provider_id,job_id,input_text,output_text,cwd,kind,redacted,input_truncated,output_truncated,note,updated)
 VALUES(?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(run_id,provider_id) DO UPDATE SET output_text=CASE WHEN execution_payloads.note<>'' THEN '' ELSE excluded.output_text END,redacted=max(execution_payloads.redacted,excluded.redacted),output_truncated=excluded.output_truncated,updated=excluded.updated`, run, id, job, input, output, Text(item.Str("cwd"), 512), kind, masked || hidIn || hidOut || note != "", cutIn, cutOut, note, now); err != nil {
		return err
	}
	if _, err := tx.Exec("UPDATE job_runs SET tool_seen=1,heartbeat=?,stage=? WHERE id=?", now, op, run); err != nil {
		return err
	}
	_, err := tx.Exec("INSERT INTO progress(job_id,at,kind,label) VALUES(?,?,'tool',?)", job, now, op+" · "+state)
	return err
}
