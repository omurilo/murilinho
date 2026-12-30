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
	if text == agentShortcuts["agent_watch"] && e.has("_selected") {
		return watchSelected(tx, id, e)
	}
	if m := stopPR.FindStringSubmatch(text); m != nil {
		result, err := tx.Exec("UPDATE agent_watches SET next=0 WHERE job=? AND next>0", m[1])
		if err != nil {
			return "", err
		}
		if n, _ := result.RowsAffected(); n == 0 {
			res, err := tx.Exec("UPDATE agent_thread_watch SET due=0 WHERE job=? AND due>0", m[1])
			if err != nil {
				return "", err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return "Acompanhamento inativo ou inexistente.", nil
			}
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

// Monitor only a thread explicitly selected by the owner. Keep timestamps,
// never the external messages, in the subscription. Each change and its
// notification commit together. Do not call a provider to poll Slack.
func watchSelected(tx *sql.Tx, id int64, e Event) (string, error) {
	source := obj(e["_selected"])
	if !slackOwnerRequest(e) || e.str("channel") != botDM || !slackID.MatchString(source.str("channel")) || !menuStamp.MatchString(source.str("thread_ts")) || !menuStamp.MatchString(e.thread()) {
		return "Selecione uma mensagem na conversa que deseja acompanhar.", nil
	}
	now := unixNow()
	_, err := tx.Exec("INSERT INTO agent_thread_watch(job,channel,root,destination,seen,due,expires) VALUES(?,?,?,?,?,?,?)", id, source.str("channel"), source.str("thread_ts"), e.thread(), e.str("ts"), now, now+86400)
	return fmt.Sprintf("Acompanhamento #%d ativo por 24 h. Aviso nesta DM sobre novas respostas. Para encerrar, use parar acompanhamento #%d.", id, id), err
}
func (r Runtime) checkConversation(ctx context.Context, api slackRequest) error {
	var job, rev int64
	var ch, root, dest, seen string
	var expires float64
	now := unixNow()
	err := r.DB.QueryRowContext(ctx, "SELECT job,channel,root,destination,seen,expires,revision FROM agent_thread_watch WHERE due>0 AND due<=? ORDER BY due LIMIT 1", now).Scan(&job, &ch, &root, &dest, &seen, &expires, &rev)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	body := ""
	due := now + 120
	if expires <= now {
		due = 0
		body = "Prazo de 24 h encerrado."
	} else {
		reader := slackReader{api: api}
		e := Event{"channel": ch, "user": owner, "kind": "request"}
		page, err := reader.read(ctx, e, "conversations.replies", Event{"channel": ch, "ts": root, "oldest": seen, "inclusive": false, "limit": 15})
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			if panelIn(page.str("error"), "not_in_channel", "channel_not_found", "thread_not_found", "missing_scope", "no_permission") {
				due = 0
				body = "Não consegui acessar a thread. Acompanhamento encerrado."
			} else {
				due = now + 300
			}
		} else {
			rows := slackItems(page["messages"])
			slackSort(rows)
			n := 0
			for _, m := range rows {
				ts := m.str("ts")
				if !menuStamp.MatchString(ts) || slackTime(ts) <= slackTime(seen) {
					continue
				}
				seen = ts
				if m.str("user") != botUser && m.str("user") != owner {
					n++
				}
			}
			if n > 0 {
				body = fmt.Sprintf("%d nova(s) resposta(s) na conversa acompanhada. https://slack.com/archives/%s/p%s", n, ch, strings.ReplaceAll(root, ".", ""))
			}
		}
	}
	return transaction(r.DB, func(tx *sql.Tx) error {
		res, err := tx.Exec("UPDATE agent_thread_watch SET seen=?,due=?,revision=revision+1 WHERE job=? AND due>0 AND revision=?", seen, due, job, rev)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 || body == "" {
			return nil
		}
		key := fmt.Sprintf("notice:thread-watch:%d:%d", job, rev)
		event := Event{"channel": botDM, "kind": "system_notice", "ts": slackStamp(time.Now()), "thread_ts": dest}
		_, err = tx.Exec("INSERT INTO jobs(event_key,event,status,response,created,updated,conversation,kind) VALUES(?,?,'ready',?,?,?,?,'system_notice')", key, jsonText(event), fmt.Sprintf("#%d · %s", job, body), now, now, key)
		return err
	})
}
