package app

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"murilinho/internal/base"

	_ "modernc.org/sqlite"
)

func openReadOnly(path string) (*sql.DB, error) {
	p, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: p, RawQuery: "mode=ro&_pragma=busy_timeout(3000)&_pragma=query_only(1)"}
	db, err := sql.Open("sqlite", u.String())
	if err == nil {
		db.SetMaxOpenConns(1)
	}
	return db, err
}

type Summary struct {
	Motor   string
	Workers int
	Counts  map[string]int
	Pauses  []string
}

func status(tx *sql.Tx) (Summary, error) {
	var s Summary
	err := tx.QueryRow("SELECT (SELECT value FROM config WHERE key='motor'),coalesce((SELECT value FROM config WHERE key='workers'),8)").Scan(&s.Motor, &s.Workers)
	if err != nil {
		return s, err
	}
	s.Counts = map[string]int{}
	rows, err := tx.Query("SELECT status,count(*) FROM jobs GROUP BY status")
	if err != nil {
		return s, err
	}
	defer rows.Close()
	for rows.Next() {
		var k string
		var n int
		if err = rows.Scan(&k, &n); err != nil {
			return s, err
		}
		s.Counts[k] = n
	}
	if err = rows.Err(); err != nil {
		return s, err
	}
	pauses, err := tx.Query("SELECT motor,until_at,known FROM engine_pauses")
	if err != nil {
		return s, err
	}
	defer pauses.Close()
	zone, err := time.LoadLocation("America/Sao_Paulo")
	if err != nil {
		return s, err
	}
	for pauses.Next() {
		var motor string
		var until float64
		var known bool
		if err = pauses.Scan(&motor, &until, &known); err != nil {
			return s, err
		}
		msg := "próxima verificação"
		if known {
			msg = "reset informado"
		}
		s.Pauses = append(s.Pauses, fmt.Sprintf("%s: %s até %s", motor, msg, time.Unix(int64(until), 0).In(zone).Format("02/01 15:04 MST")))
	}
	return s, pauses.Err()
}

type Report struct {
	Summary
	Jobs, Sessions, Runs, Steps, Handoffs, Approvals, InvalidEvents, KeyMismatch, ConversationMismatch, OrphanRuns, InvalidSessions int
	Decisions                                                                                                                       map[string]int
}

func audit(tx *sql.Tx, s Summary) (Report, error) {
	r := Report{Summary: s, Decisions: map[string]int{}}
	err := tx.QueryRow(`SELECT (SELECT count(*) FROM sessions),(SELECT count(*) FROM job_runs),
 (SELECT count(*) FROM execution_steps),(SELECT count(*) FROM shared_handoffs),
 (SELECT count(*) FROM task_authorizations),
 (SELECT count(*) FROM job_runs r LEFT JOIN jobs j ON j.id=r.job_id WHERE j.id IS NULL),
 (SELECT count(*) FROM sessions WHERE motor NOT IN ('codex','claude') OR length(session_id)=0 OR length(conversation)=0)`).Scan(&r.Sessions, &r.Runs, &r.Steps, &r.Handoffs, &r.Approvals, &r.OrphanRuns, &r.InvalidSessions)
	if err != nil {
		return r, err
	}
	rows, err := tx.Query("SELECT event_key,conversation,event FROM jobs")
	if err != nil {
		return r, err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var conv sql.NullString
		var raw []byte
		if err = rows.Scan(&key, &conv, &raw); err != nil {
			return r, err
		}
		r.Jobs++
		if strings.HasPrefix(key, "notice:") {
			var notice Event
			if json.Unmarshal(raw, &notice) != nil || notice.Str("kind") != "system_notice" || notice.Str("channel") == "" {
				r.InvalidEvents++
				continue
			}
			if conv.String != "system:"+strings.TrimPrefix(key, "notice:") {
				r.ConversationMismatch++
			}
			r.Decisions["notice"]++
			continue
		}
		e, ok := parseEvent(raw)
		if !ok {
			r.InvalidEvents++
			continue
		}
		if key != eventKey(e) {
			r.KeyMismatch++
		}
		if conv.String != eventConversation(e) {
			r.ConversationMismatch++
		}
		action, _ := eventDecision(e)
		r.Decisions[action]++
	}
	return r, rows.Err()
}
func run() error {
	if len(os.Args) < 2 || len(os.Args) != 3 || (os.Args[1] != "status" && os.Args[1] != "audit") {
		return cli(os.Args[1:])
	}
	if len(os.Args) != 3 {
		return fmt.Errorf("uso: murilinho status|audit CAMINHO_SQLITE")
	}
	return inspect(os.Args[1], os.Args[2])
}
func inspect(action, path string) error {
	if base.Exists(filepath.Join(filepath.Dir(path), "identity.json")) {
		if err := loadIdentity(filepath.Dir(path)); err != nil {
			return err
		}
	}
	db, err := openReadOnly(path)
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	s, err := status(tx)
	if err != nil {
		return err
	}
	switch action {
	case "status":
		fmt.Printf("Motor: %s · paralelismo: %d\nEm execução: %d · aguardando: %d · revisão necessária: %d\n", s.Motor, s.Workers, s.Counts["running"], s.Counts["pending"]+s.Counts["retry_wait"], s.Counts["needs_review"])
		if len(s.Pauses) == 0 {
			fmt.Println("Sem pausa por cota.")
		}
		for _, p := range s.Pauses {
			fmt.Println(p)
		}
	case "audit":
		r, err := audit(tx, s)
		if err != nil {
			return err
		}
		if slackTeam == "" {
			r.Decisions = nil
		}
		if err = json.NewEncoder(os.Stdout).Encode(r); err != nil {
			return err
		}
		if r.InvalidEvents+r.KeyMismatch+r.ConversationMismatch+r.OrphanRuns+r.InvalidSessions != 0 {
			return fmt.Errorf("divergências encontradas")
		}
	default:
		return fmt.Errorf("comando desconhecido")
	}
	return nil
}

// Main runs the command of the terminal.
func Main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
