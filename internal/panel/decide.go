package panel

import (
	"context"
	"database/sql"
	"strings"

	"murilinho/internal/approval"
	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/review"
	"murilinho/internal/rules"
	"murilinho/internal/slack"
	"murilinho/internal/store"
)

func panelValidate(ctx context.Context, h Program, db *sql.DB, root string, id int64, p Event) (Event, error) {
	var raw, status, code string
	if err := db.QueryRow("SELECT event,status,coalesce(error,'') FROM jobs WHERE id=?", id).Scan(&raw, &status, &code); err != nil {
		return nil, err
	}
	if !review.Open(status) || strings.HasPrefix(code, "tool_permission:") && p["tool_permission_confirmed"] != true {
		return nil, approval.Refused("Confira o pedido e as permissões originais.")
	}
	e := base.Parse(raw)
	if e == nil {
		return nil, approval.Refused("Evento inválido.")
	}
	e["_review_resume"] = true
	msgs, err := h.History(ctx, e)
	if err != nil {
		return nil, approval.Refused("Falha ao validar contexto no Slack.")
	}
	if len(msgs) > 8 {
		msgs = msgs[len(msgs)-8:]
	}
	preview := []Event{}
	for _, m := range msgs {
		if m.Str("ts") != "" {
			preview = append(preview, Event{"ts": m.Str("ts"), "text": rules.Clean(m.Str("text"), 1000)})
		}
	}
	return Event{"context_preview": preview, "access": e.Str("_context_access"), "event": raw}, nil
}

// Mutate applies a decision about one request and returns it updated.
func Mutate(ctx context.Context, h Program, db *sql.DB, root string, id int64, p Event) (Event, error) {
	action := p.Str("action")
	var err error
	var preview Event
	if action == "authorization_propose" {
		if err = review.VerifyOwner(ctx, db, id, slack.Client{Root: root}.Call); err != nil {
			return nil, err
		}
	}
	if action == "validate_context" {
		preview, err = panelValidate(ctx, h, db, root, id, p)
		if err != nil {
			return nil, err
		}
	}
	if action == "authorization_grant" {
		if err = panelPassword(h, root, p); err != nil {
			return nil, err
		}
	}
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	job, err := store.One(tx, "SELECT * FROM jobs WHERE id=?", id)
	if err != nil {
		return nil, err
	}
	if len(job) == 0 {
		return nil, approval.Refused("Pedido não encontrado.")
	}
	msg := ""
	if strings.HasPrefix(action, "authorization_") {
		var v int64
		if err = tx.QueryRow("SELECT coalesce((SELECT version FROM authorization_versions WHERE job_id=?),0)", id).Scan(&v); err != nil {
			return nil, err
		}
		if !review.SameVersion(p, "authorization_version", v) {
			return nil, approval.Refused("Proposta alterada. Atualize antes de decidir.")
		}
		if action == "authorization_propose" {
			_, err = approval.Propose(tx, id, p.Str("proposal"), store.Int(p["ttl_minutes"]), 0, "")
		} else {
			msg, err = review.Decide(tx, event.Owner, id, store.Int(p["authorization_id"]), strings.TrimPrefix(action, "authorization_"), "panel", "")
		}
	} else {
		err = review.Change(tx, job, p, preview)
	}
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	out, err := Details(h, db, root, id)
	if err != nil {
		return nil, err
	}
	if preview != nil {
		out["context_preview"] = preview["context_preview"]
	}
	if msg != "" {
		out["authorization_resume_message"] = msg
	}
	return out, nil
}
