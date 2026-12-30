package main

import (
	"context"
	"database/sql"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

var watchPR = regexp.MustCompile(`(?i)^acompanhar pr <?(https://github\.com/[a-z0-9_.-]+/[a-z0-9_.-]+/pull/[1-9][0-9]*)/?(?:\|[^>]+)?>?$`)
var stopPR = regexp.MustCompile(`(?i)^parar acompanhamento #?([0-9]+)$`)

func watchCommand(tx *sql.Tx, id int64, e Event, text string) (string, error) {
	if m := stopPR.FindStringSubmatch(text); m != nil {
		result, err := tx.Exec("UPDATE agent_watches SET next=0 WHERE job=? AND next>0", m[1])
		if err != nil {
			return "", err
		}
		if n, _ := result.RowsAffected(); n == 0 {
			return "Acompanhamento inativo ou inexistente.", nil
		}
		return "Acompanhamento encerrado.", nil
	}
	if m := watchPR.FindStringSubmatch(text); m != nil {
		now := unixNow()
		_, err := tx.Exec("INSERT INTO agent_watches(job,url,thread,next,expires) VALUES(?,?,?,?,?)", id, m[1], e.thread(), now, now+86400)
		return fmt.Sprintf("Acompanhamento #%d por até 24 h. Aviso aqui sobre CI e pedidos de alteração. Para encerrar, use parar acompanhamento #%d.", id, id), err
	}
	if strings.HasPrefix(strings.ToLower(text), "acompanhar pr ") {
		return "Use acompanhar pr https://github.com/ORG/REPO/pull/123", nil
	}
	return "", nil
}

func readPR(ctx context.Context, url string) Event {
	if !watchPR.MatchString("acompanhar pr "+url) || strings.ContainsAny(url, "<>|") {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "gh", "pr", "view", url, "--json", "state,reviewDecision,statusCheckRollup,latestReviews", "--jq", "{state,reviewDecision,statusCheckRollup:[.statusCheckRollup[]? | {state,conclusion}],changesRequested:any(.latestReviews[]?; .state==\"CHANGES_REQUESTED\")}").Output()
	if err != nil {
		return nil
	}
	return panelDecode(string(out))
}
func prState(pr Event) (string, bool) {
	if panelIn(pr.str("state"), "CLOSED", "MERGED") {
		return "PR encerrada", true
	}
	if pr.str("state") != "OPEN" {
		return "Consulta indisponível", false
	}
	checks := slackItems(pr["statusCheckRollup"])
	ci := "CI sem verificações"
	if len(checks) > 0 {
		ci = "CI passou"
	}
	for _, check := range checks {
		state := check.str("conclusion")
		if state == "" {
			state = check.str("state")
		}
		if panelIn(state, "ERROR", "FAILURE", "TIMED_OUT", "CANCELLED", "ACTION_REQUIRED", "STARTUP_FAILURE") {
			ci = "CI falhou"
			break
		}
		if !panelIn(state, "SUCCESS", "SKIPPED", "NEUTRAL") {
			ci = "CI em andamento"
		}
	}
	if pr.str("reviewDecision") == "CHANGES_REQUESTED" || pr["changesRequested"] == true {
		return ci + " · alterações solicitadas", false
	}
	return ci, ci == "CI passou"
}

func (r Runtime) checkPR(ctx context.Context, read func(context.Context, string) Event) error {
	var job, rev int64
	var url, thread, last string
	var expires float64
	now := unixNow()
	err := r.DB.QueryRowContext(ctx, "SELECT job,url,thread,expires,state,revision FROM agent_watches WHERE next>0 AND next<=? ORDER BY next,job LIMIT 1", now).Scan(&job, &url, &thread, &expires, &last, &rev)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	state, finished := "Prazo de 24 h encerrado", true
	if now < expires {
		state, finished = prState(read(ctx, url))
	}
	if ctx.Err() != nil {
		return nil
	}
	next := now + 120
	if finished {
		next = 0
	}
	return transaction(r.DB, func(tx *sql.Tx) error {
		res, err := tx.Exec("UPDATE agent_watches SET state=?,next=?,revision=revision+1 WHERE job=? AND next>0 AND revision=?", state, next, job, rev)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 || state == last {
			return nil
		}
		event := Event{"channel": botDM, "kind": "system_notice", "ts": slackStamp(time.Now()), "thread_ts": thread}
		key := fmt.Sprintf("notice:watch:%d:%d", job, rev)
		_, err = tx.Exec("INSERT INTO jobs(event_key,event,status,response,created,updated,conversation,kind) VALUES(?,?,'ready',?,?,?,?,'system_notice')", key, jsonText(event), fmt.Sprintf("#%d · %s\n%s", job, state, url), now, now, key)
		return err
	})
}
