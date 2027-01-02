package app

import (
	"database/sql"
	"errors"
	"strconv"
	"strings"

	"murilinho/internal/approval"
	"murilinho/internal/event"
	"murilinho/internal/review"
)

func decideGrant(tx *sql.Tx, id, aid int64, action, source, key string) (string, error) {
	return decideGrantAs(tx, event.Owner, id, aid, action, source, key)
}

func decideGrantAs(tx *sql.Tx, actor string, id, aid int64, action, source, key string) (string, error) {
	d, err := approval.Decide(tx, actor, id, aid, action, source, key)
	if err != nil || !d.Config {
		return d.Text, err
	}
	note, err := review.Auto(tx, d.Job, aid)
	return d.Text + " " + note, err
}

func slackDecision(tx *sql.Tx, e Event, eventKey string) (string, error) {
	m := approval.DecisionCmd.FindStringSubmatch(e.Str("text"))
	if m == nil {
		return "", nil
	}
	if !event.FromOwner(e) || !event.OwnerHome(e.Str("channel")) || e.Has("files") || e.Has("attachments") || e.Has("subtype") || e.Has("edited") || eventKey == "" {
		return "Autorização recusada. Use uma mensagem própria, nova, na DM do bot ou no canal de trabalho, sem anexos.", nil
	}
	id, x := strconv.ParseInt(m[2], 10, 64)
	aid, y := strconv.ParseInt(m[3], 10, 64)
	if x != nil || y != nil {
		return "Identificador inválido.", nil
	}
	action := map[string]string{"autorizar": "grant", "negar": "deny", "revogar": "revoke"}[strings.ToLower(m[1])]
	msg, err := decideGrant(tx, id, aid, action, "slack", eventKey)
	var p approval.Refused
	if errors.As(err, &p) {
		return p.Error(), nil
	}
	return msg, err
}
