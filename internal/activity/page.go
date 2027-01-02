package activity

import (
	"database/sql"
	"net/url"
	"strconv"
	"strings"

	"murilinho/internal/base"
	"murilinho/internal/store"
)

// Page lists the latest steps, messages and approvals, one page at a time.
// notice describes the messages that waited for an approval.
func Page(db *sql.DB, q url.Values, notice func(Event) (string, string)) (Event, error) {
	before, err := strconv.ParseFloat(q.Get("before"), 64)
	if err != nil || !(before > 0) {
		before = 1e12
	}
	job, _ := strconv.ParseInt(q.Get("job"), 10, 64)
	find, _ := cutText(strings.ToLower(strings.TrimSpace(q.Get("q"))), 100)
	kind := q.Get("kind")
	if !base.In(kind, "tool", "message", "failed", "approval") {
		kind = ""
	}
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// Each source walks back from its newest row and stops at one page.
	rows, err := store.Rows(tx, `SELECT * FROM (
 SELECT * FROM (SELECT 'step' AS type,s.id,s.job_id,s.first_seen AS at,s.updated,s.operation AS label,s.tool AS kind,
  CASE WHEN s.status='running' AND (r.id IS NULL OR r.finished IS NOT NULL) THEN 'interrupted' ELSE s.status END AS status,
  CASE WHEN p.redacted AND p.input_text LIKE '[dados sens%' THEN '' ELSE substr(coalesce(p.input_text,''),1,300) END AS preview
  FROM execution_steps s LEFT JOIN job_runs r ON r.id=s.run_id LEFT JOIN execution_payloads p ON p.run_id=s.run_id AND p.provider_id=s.provider_id
  WHERE ?4 IN ('','tool','failed') AND s.first_seen<?1 AND (?2=0 OR s.job_id=?2) AND (?4!='failed' OR s.status='failed')
  AND (?3='' OR instr(lower(s.operation),?3) OR instr(lower(substr(coalesce(p.input_text,''),1,2000)),?3)) ORDER BY s.id DESC LIMIT ?5)
 UNION ALL SELECT * FROM (SELECT 'note',id,job_id,at,at,label,kind,CASE WHEN kind='error' THEN 'failed' ELSE '' END,'' FROM progress
  WHERE kind NOT IN ('tool','heartbeat','session') AND (?4='' OR ?4='message' AND kind='message' OR ?4='failed' AND kind='error') AND at<?1 AND (?2=0 OR job_id=?2)
  AND (?3='' OR instr(lower(label),?3)) ORDER BY id DESC LIMIT ?5)
 UNION ALL SELECT * FROM (SELECT 'approval',id,job_id,created,coalesce(decided_at,created),proposal,scope,
  CASE WHEN status IN ('pending','granted') AND expires_at<=?6 THEN 'expired' ELSE status END,'' FROM task_authorizations
  WHERE ?4 IN ('','approval') AND created<?1 AND (?2=0 OR job_id=?2) AND (?3='' OR instr(lower(proposal),?3)) ORDER BY id DESC LIMIT ?5)
 ) ORDER BY at DESC,id DESC LIMIT ?5`, before, job, find, kind, activityPage, store.Now())
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		if r.Str("type") == "approval" {
			r["label"], r["detail"] = approvalRecord(r.Str("label"), notice)
			r["preview"] = strings.SplitN(r.Str("detail"), "\n", 2)[0]
		}
		n := 4000
		if r.Str("type") == "step" {
			n = 300
		}
		r["label"] = Text(r.Str("label"), n)
		r["preview"] = Text(r.Str("preview"), 300)
	}
	return Event{"items": rows, "more": len(rows) == activityPage, "now": store.Now()}, nil
}

// approvalRecord turns the stored proposal, which is the raw request of the
// engine, into the same title and input the step will have.
func approvalRecord(proposal string, notice func(Event) (string, string)) (string, string) {
	p := base.Parse(proposal)
	item := Event{"type": "tool_use", "name": p["tool"], "input": p["input"]}
	switch {
	case p == nil:
		return proposal, proposal
	case p.Str("target") != "" && p["input"] == nil:
		return notice(p)
	case p.Has("changes"):
		item = Event{"type": "file_change", "changes": p["changes"]}
	case p.Has("command"):
		item = Event{"type": "command_execution", "command": p["command"]}
	}
	body, _ := stepInput(item)
	if body == "" {
		body = fieldsText(p)
	}
	return stepTitle(item), Text(body, recordInput)
}

// Step is one step with its input and output.
func Step(db *sql.DB, id int64) (Event, error) {
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	s, err := store.One(tx, `SELECT s.id,s.job_id,s.run_id,s.operation,s.tool,s.status,s.exit_code,s.first_seen,s.updated,s.verified_at,s.verified_note,
 p.input_text AS input,p.output_text AS output,p.cwd,p.redacted,p.input_truncated,p.output_truncated,coalesce(p.note,'Comando e saída não foram gravados nesta execução.') AS note,
 p.run_id IS NOT NULL AS captured,j.motor,j.model,r.worker,r.session_id,r.finished AS run_finished
 FROM execution_steps s JOIN jobs j ON j.id=s.job_id LEFT JOIN job_runs r ON r.id=s.run_id
 LEFT JOIN execution_payloads p ON p.run_id=s.run_id AND p.provider_id=s.provider_id WHERE s.id=?`, id)
	if err != nil {
		return nil, err
	}
	if len(s) == 0 {
		return nil, sql.ErrNoRows
	}
	for _, k := range []string{"captured", "redacted", "input_truncated", "output_truncated"} {
		s[k] = store.Flag(s[k])
	}
	s["operation"] = Text(s.Str("operation"), 1000)
	s["input"], s["output"] = Text(s.Str("input"), recordInput), Text(s.Str("output"), recordOutput)
	return s, nil
}
