package app

import (
	"database/sql"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"murilinho/internal/access"
	"murilinho/internal/approval"
	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/gate"
	"murilinho/internal/models"
	"murilinho/internal/panel"
	"murilinho/internal/slack"
	"murilinho/internal/store"
)

var parallelCmd = regexp.MustCompile("^paralelo +[+-]?[0-9]+$")
var steerCmd = regexp.MustCompile("^steering( (status|on|off|[0-9]{1,3}))?$")

func summaryText(s Summary) string {
	pause := strings.Join(s.Pauses, "\n")
	if pause == "" {
		pause = "Sem pausa por cota."
	}
	return fmt.Sprintf("Motor: %s · paralelismo: %d\nEm execução: %d · aguardando: %d · revisão necessária: %d\n%s", s.Motor, s.Workers, s.Counts["running"], s.Counts["pending"]+s.Counts["retry_wait"], s.Counts["needs_review"], pause)
}

// homeWords changes what an answer says about Slack in a profile without it.
func homeWords(s string) string {
	if !event.PanelOnly() {
		return s
	}
	return homeNames.Replace(s)
}

var homeNames = strings.NewReplacer("na DM do bot ou no canal de trabalho", "na conversa do painel", "na DM do bot", "na conversa do painel", "na DM", "na conversa do painel", "nesta thread", "nesta conversa", "Em uma thread", "Em uma conversa", "Fora de uma thread", "Fora dela", "Na thread de um pedido", "Na conversa de um pedido", "em duas mensagens efêmeras somente ao dono", "no terminal, com murilinho remote access")

func command(tx *sql.Tx, id int64, e Event) (string, error) {
	reply, err := runCommand(tx, id, e)
	return homeWords(reply), err
}

func runCommand(tx *sql.Tx, id int64, e Event) (string, error) {
	action, reason := eventDecision(e)
	if action == "local" {
		if reason == "greeting" {
			return "oi! pode mandar o pedido.", nil
		}
		return "oi! como posso ajudar?", nil
	}
	if e.Str("kind") != "request" || e.Str("user") != event.Owner {
		return delegatedCommand(tx, id, e)
	}
	if reply, err := agentCommand(tx, id, e); err != nil || reply != "" {
		return reply, err
	}
	text := strings.ToLower(strings.TrimSpace(event.LeadingMention.ReplaceAllString(strings.TrimSpace(e.Str("text")), "")))
	keyType, m := matchCommand(text)
	if keyType == "approval" {
		return slackDecision(tx, e, event.Key(e))
	}
	switch keyType {
	case "updates":
		if !event.FromOwner(e) || !event.OwnerHome(e.Str("channel")) || e.Has("files") || e.Has("attachments") || e.Has("subtype") || e.Has("edited") || e.Has("_review_resume") {
			return "Use uma mensagem nova na DM do bot ou no canal de trabalho, sem anexos.", nil
		}
		root, err := os.Getwd()
		if err != nil {
			return "", err
		}
		return updateCommand(tx, root, text)
	case "permission":
		if !event.FromOwner(e) || !event.OwnerHome(e.Str("channel")) || e.Has("files") || e.Has("attachments") || e.Has("subtype") || e.Has("edited") || e.Has("_review_resume") {
			return "Use uma mensagem nova na DM do bot ou no canal de trabalho, sem anexos.", nil
		}
		return gate.SetMode(tx, m[1])
	case "gate":
		if !event.FromOwner(e) || !event.OwnerHome(e.Str("channel")) || e.Has("files") || e.Has("attachments") || e.Has("subtype") || e.Has("edited") || e.Has("_review_resume") {
			return "Use uma mensagem nova na DM do bot ou no canal de trabalho, sem anexos.", nil
		}
		return gate.Switch(tx, m[1])
	case "sites":
		if !event.FromOwner(e) || !event.OwnerHome(e.Str("channel")) || e.Has("files") || e.Has("attachments") || e.Has("subtype") || e.Has("edited") || e.Has("_review_resume") {
			return "Use uma mensagem nova na DM do bot ou no canal de trabalho, sem anexos.", nil
		}
		return gate.SetSites(tx, m)
	case "talk":
		return talkCommand(tx, id, e, m[1])
	case "approval_ttl":
		if !event.FromOwner(e) || !event.OwnerHome(e.Str("channel")) || e.Has("files") || e.Has("attachments") || e.Has("subtype") || e.Has("edited") || e.Has("_review_resume") {
			return "Use uma mensagem nova na DM do bot ou no canal de trabalho, sem anexos.", nil
		}
		return approval.SetTTL(tx, m[1])
	case "access":
		if !event.FromOwner(e) || !event.OwnerHome(e.Str("channel")) || e.Has("files") || e.Has("attachments") || e.Has("subtype") || e.Has("edited") || e.Has("_review_resume") {
			return "Use uma mensagem nova na DM do bot ou no canal de trabalho, sem anexos.", nil
		}
		return access.Command(tx, m, event.Key(e))
	case "work":
		if event.PanelOnly() {
			return "Este perfil não está conectado ao Slack. Aqui no painel eu já leio tudo sem menção.", nil
		}
		return workCommand(tx, e, m)
	case "tunnel":
		return "O túnel só pode ser controlado na DM do bot ou no canal de trabalho. Envie o comando por lá, sem anexos.", nil
	case "help":
		if !event.OwnerHome(e.Str("channel")) || e.Has("files") || e.Has("attachments") {
			return "Os comandos ficam na DM do bot ou no canal de trabalho. Envie ajuda por lá.", nil
		}
		reply, _ := commandMenu(0)
		return reply, nil
	case "quota":
		return "Consulte a cota na DM do bot ou no canal de trabalho.", nil
	case "queue":
		s, err := status(tx)
		if err != nil {
			return "", err
		}
		line, err := queueText(tx, store.Now())
		return summaryText(s) + line, err
	case "economy":
		var n, in, cached, out, ignored, batched int
		err := tx.QueryRow(`SELECT count(*),coalesce(sum(json_extract(usage_json,'$.input_tokens')),0),coalesce(sum(json_extract(usage_json,'$.cached_input_tokens')),0),coalesce(sum(json_extract(usage_json,'$.output_tokens')),0),(SELECT count(*) FROM jobs WHERE status='ignored'),(SELECT count(*) FROM jobs WHERE parent_id IS NOT NULL) FROM job_runs WHERE json_valid(usage_json)`).Scan(&n, &in, &cached, &out, &ignored, &batched)
		return fmt.Sprintf("%d ignorados, %d agrupados. Uso em %d execuções: entrada %d, cache %d, saída %d.", ignored, batched, n, in, cached, out), err
	}
	if keyType == "parallel" {
		v, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(text, "paralelo ")))
		if err != nil || v < 1 || v > panel.MaxWorkers {
			return "Use um número inteiro positivo, como paralelo 8.", nil
		}
		_, err = tx.Exec("INSERT OR REPLACE INTO config VALUES('workers',?)", v)
		return fmt.Sprintf("Paralelismo ajustado para %d", v), err
	}
	if keyType == "steering" {
		v := m[2]
		switch v {
		case "", "status":
		case "on", "off":
			if _, err := tx.Exec("INSERT OR REPLACE INTO config VALUES('steering_enabled',?)", map[string]string{"on": "1", "off": "0"}[v]); err != nil {
				return "", err
			}
		default:
			n, _ := strconv.Atoi(v)
			if n < 1 || n > 300 {
				return "Use steering de 1 a 300 segundos.", nil
			}
			if _, err := tx.Exec("INSERT OR REPLACE INTO config VALUES('steering_window_seconds',?)", n); err != nil {
				return "", err
			}
		}
		return fmt.Sprintf("Steering %s · janela de %s segundos.", map[string]string{"1": "ligado", "0": "desligado"}[store.Conf(tx, "steering_enabled", "1")], store.Conf(tx, "steering_window_seconds", "30")), nil
	}
	if keyType == "specialist" {
		root, err := os.Getwd()
		if err != nil {
			return "", err
		}
		return specialistCommand(tx, root, id, e, m[1])
	}
	if keyType == "model" || keyType == "submodel" || keyType == "planmodel" {
		return models.Request(tx, steerModelChange, id, e, keyType, m)
	}
	return "", nil
}
func classify(tx *sql.Tx, id int64, e Event, stamp float64) error {
	if _, ok := tunnelRequest(e); ok {
		_, err := tx.Exec("UPDATE jobs SET status='local_tunnel' WHERE id=? AND status='pending'", id)
		return err
	}
	if key, _ := matchCommand(strings.ToLower(strings.TrimSpace(event.LeadingMention.ReplaceAllString(strings.TrimSpace(e.Str("text")), "")))); key == "quota" && event.FromOwner(e) && event.OwnerHome(e.Str("channel")) {
		_, err := tx.Exec("UPDATE jobs SET status='local_quota' WHERE id=? AND status='pending'", id)
		return err
	}
	if reply, err := command(tx, id, e); err != nil {
		return err
	} else if reply == models.Pending {
		_, err = tx.Exec("UPDATE jobs SET status='local_models' WHERE id=? AND status='pending'", id)
		return err
	} else if reply != "" {
		_, err = tx.Exec("UPDATE jobs SET status='ready',response=? WHERE id=?", reply, id)
		return err
	}
	if event.FromOwner(e) && e.Str("channel") == event.BotDM && e.Has("_peer") {
		result, err := tx.Exec(`UPDATE jobs SET motor=(SELECT CASE motor WHEN 'claude' THEN 'codex' ELSE 'claude' END FROM jobs WHERE id=?1)
 WHERE id=?2 AND EXISTS(SELECT 1 FROM jobs WHERE id=?1 AND status='done' AND conversation=?3 AND json_extract(event,'$.user')=?4 AND kind='request')`, e.Str("_peer"), id, event.Conversation(e), event.Owner)
		if err != nil {
			return err
		}
		if n, _ := result.RowsAffected(); n != 1 {
			_, err = tx.Exec("UPDATE jobs SET status='ready',response='Resposta original indisponível.' WHERE id=?", id)
		}
		return err
	}
	var motor string
	if err := tx.QueryRow("SELECT coalesce(motor,'') FROM jobs WHERE id=?", id).Scan(&motor); err != nil {
		return err
	}
	if _, err := tx.Exec("UPDATE jobs SET model=? WHERE id=?", models.Topic(tx, event.Conversation(e), motor), id); err != nil {
		return err
	}
	if isIndependent(e) {
		return delegateRead(tx, id, stamp)
	}
	if standaloneAgentEvent(e) {
		return nil
	}
	if store.Conf(tx, "steering_enabled", "1") == "1" {
		if err := steer(tx, id, e, "message", ""); err != nil {
			return err
		}
	}
	return offerParallel(tx, id, e, stamp)
}

// steerModelChange is how a choice of model reaches a request in progress.
func steerModelChange(tx *sql.Tx, job int64, e Event, model string) error {
	return steer(tx, job, e, "model", model)
}

func steer(tx *sql.Tx, id int64, e Event, kind, model string) error {
	var parent int64
	var active bool
	window, _ := strconv.Atoi(store.Conf(tx, "steering_window_seconds", "30"))
	now := store.Now()
	err := tx.QueryRow(`SELECT j.id,l.active FROM jobs j JOIN live_turns l ON j.id=l.job_id JOIN jobs s ON s.id=? WHERE j.status='running' AND j.conversation=s.conversation AND j.id<s.id AND json_extract(j.event,'$.user')=json_extract(s.event,'$.user') AND ((?='model' AND j.motor='codex') OR (?='message' AND j.motor=s.motor AND s.created BETWEEN l.started-5 AND l.started+?)) ORDER BY j.id LIMIT 1`, id, kind, kind, window).Scan(&parent, &active)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	if kind == "model" {
		if _, err = tx.Exec("UPDATE steering_messages SET state='superseded',updated=? WHERE job_id=? AND kind='model' AND state IN ('pending','sent','accepted')", now, parent); err != nil {
			return err
		}
		if !active {
			_, err = tx.Exec("UPDATE jobs SET model=? WHERE id=?", model, parent)
			return err
		}
	} else {
		if _, err = tx.Exec("UPDATE jobs SET status='steering_wait',parent_id=?,error='steering_pending' WHERE id=?", parent, id); err != nil {
			return err
		}
	}
	_, err = tx.Exec("INSERT INTO steering_messages VALUES(?,?,?,?,?,'pending',?,?)", slack.MessageID(event.Key(e)), parent, id, kind, model, now, now)
	return err
}
func controls(db *sql.DB, parent int64) []Event {
	rows, err := db.Query("SELECT m.id,m.kind,coalesce(m.model,''),j.event FROM steering_messages m JOIN jobs j ON m.source_job_id=j.id WHERE m.job_id=? AND m.state='pending' ORDER BY m.created,m.source_job_id", parent)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var id, kind, model string
		var b []byte
		if rows.Scan(&id, &kind, &model, &b) != nil {
			return nil
		}
		e, ok := event.Parse(b)
		if !ok {
			continue
		}
		text := base.SafeText(e.Str("text"), 12000)
		if e.Has("files") || e.Has("attachments") {
			text += "\nAnexos: " + base.SafeText(base.JSON([]any{e["files"], e["attachments"]}), 2500)
		}
		out = append(out, Event{"id": id, "kind": kind, "model": model, "text": text})
	}
	return out
}
func ackControl(tx *sql.Tx, parent int64, id, state string) error {
	var prior, kind string
	var source int64
	if err := tx.QueryRow("SELECT state,kind,source_job_id FROM steering_messages WHERE id=? AND job_id=?", id, parent).Scan(&prior, &kind, &source); err != nil {
		return err
	}
	switch prior + "-" + state {
	case "pending-sent", "pending-rejected", "sent-accepted", "sent-answered", "sent-rejected", "sent-uncertain", "accepted-answered", "accepted-uncertain":
	default:
		return nil
	}
	now := time.Now().Unix()
	if _, err := tx.Exec("UPDATE steering_messages SET state=?,updated=? WHERE id=?", state, now, id); err != nil {
		return err
	}
	if kind == "message" {
		switch state {
		case "answered":
			_, err := tx.Exec("UPDATE jobs SET input_events=json_insert(coalesce(input_events,json_array(json(event))),'$[#]',json((SELECT event FROM jobs WHERE id=?))) WHERE id=?", source, parent)
			return err
		case "rejected":
			_, err := tx.Exec("UPDATE jobs SET status='pending',error=NULL,parent_id=NULL,updated=? WHERE id=?", now, source)
			return err
		case "uncertain":
			_, err := tx.Exec("UPDATE jobs SET status='needs_review',error='steering_delivery_uncertain',updated=? WHERE id=?", now, source)
			return err
		}
	}
	return nil
}
func finishControls(tx *sql.Tx, parent int64, success bool) error {
	rows, err := tx.Query("SELECT id,state FROM steering_messages WHERE job_id=? AND state IN ('pending','sent','accepted')", parent)
	if err != nil {
		return err
	}
	defer rows.Close()
	var pairs [][2]string
	for rows.Next() {
		var p [2]string
		if err = rows.Scan(&p[0], &p[1]); err != nil {
			return err
		}
		pairs = append(pairs, p)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	rows.Close()
	for _, p := range pairs {
		state := "uncertain"
		if p[1] == "pending" {
			state = "rejected"
		} else if p[1] == "accepted" && success {
			state = "answered"
		}
		if err = ackControl(tx, parent, p[0], state); err != nil {
			return err
		}
	}
	_, err = tx.Exec("DELETE FROM live_turns WHERE job_id=?", parent)
	return err
}
