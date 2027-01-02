package approval

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"murilinho/internal/access"
	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/rules"
	"murilinho/internal/store"
)

// Ask sends an action to who may decide it and waits for the answer. Anything
// but a clear yes, still in time, is a no.
func Ask(ctx context.Context, db *sql.DB, jobID, runID int64, method string, params Event) bool {
	label, proposal := Details(method, params)
	if ctx.Err() != nil || label == "" {
		return false
	}
	tx, err := db.Begin()
	if err != nil {
		return false
	}
	defer tx.Rollback()
	ttl := Minutes(tx)
	aid, err := Propose(tx, jobID, proposal, ttl, runID, method)
	if err != nil {
		return false
	}
	now := store.Now()
	key := fmt.Sprintf("approval:%d", aid)
	var rawOrigin string
	if err = tx.QueryRow("SELECT event FROM jobs WHERE id=?", jobID).Scan(&rawOrigin); err != nil {
		return false
	}
	origin := base.Parse(rawOrigin)
	place, thread := event.ApprovalPlace(origin)
	view := View(label, proposal, origin.Str("text"), jobID, aid, ttl)
	notice := Event{"channel": place, "thread_ts": thread, "kind": "system_notice", "ts": fmt.Sprint(now), "text": "", "approval_id": aid, "approval_job": jobID, "_tidy": true}
	if place == origin.Str("channel") {
		// Inside its own thread the request is already on screen.
		delete(view, "request")
	}
	view["ping"] = event.Owner
	held, asked := params["_held"].([]string)
	if asked && event.FromOwner(origin) {
		view["info"] = heldNote(held)
		notice["approval_held"] = map[bool]string{true: "cluster", false: "fixed"}[rules.OnlyCluster(held)]
	}
	if method == MessageMethod {
		notice["approval_target"] = MessageTarget(params)
	}
	if !event.FromOwner(origin) {
		who := origin.Str("user")
		notice["approval_guest"] = true
		if access.Builds(tx, origin) {
			view["lead"] = "Pedido de <@" + who + ">, que tem acesso para implementar. Esta ação fica com você."
			if len(held) > 0 {
				view["info"] = "Por que pergunta: " + strings.Join(held, "; ") + "."
			}
		} else if params["_private"] != true && rules.ReaderMay(method, params) {
			// The reader answers where they asked. The owner can still decide in the DM.
			notice["channel"], notice["thread_ts"], notice["approver"] = origin.Str("channel"), event.Thread(origin), who
			delete(view, "ping")
			view["lead"] = "<@" + who + ">, preciso da sua aprovação. Seu acesso é de leitura: libere só se for consulta."
			if store.Exec(tx, "UPDATE task_authorizations SET actor=? WHERE id=?", who, aid) != nil {
				return false
			}
		} else {
			view["lead"] = "Pedido de <@" + who + ">, que tem acesso de leitura. Esta ação não parece consulta, por isso veio para você."
		}
	}
	notice["approval_view"] = view
	if store.Exec(tx, "INSERT INTO jobs(event_key,event,status,response,created,updated,conversation,kind) VALUES(?,?,'ready',?,?,?,?,'system_notice')", "notice:"+key, base.JSON(notice), Text(view), now, now, "system:"+key) != nil || tx.Commit() != nil {
		return false
	}
	defer func() {
		tx, err := db.Begin()
		if err != nil {
			return
		}
		defer tx.Rollback()
		r, err := tx.Exec("UPDATE task_authorizations SET status='expired' WHERE id=? AND provider_run_id=? AND status IN ('pending','granted')", aid, runID)
		if err != nil {
			return
		}
		if n, _ := r.RowsAffected(); n == 1 && Audit(tx, jobID, aid, "expire", "controller") == nil {
			tx.Commit()
		}
	}()
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	next := time.Time{}
	for {
		select {
		case <-ctx.Done():
			return false
		case t := <-tick.C:
			if t.After(next) {
				if _, err := db.Exec("UPDATE job_runs SET heartbeat=?,stage=? WHERE id=? AND finished IS NULL", store.Now(), approvalStage(aid), runID); err != nil {
					return false
				}
				next = t.Add(3 * time.Second)
			}
			var status string
			var expires float64
			if db.QueryRow("SELECT status,expires_at FROM task_authorizations WHERE id=?", aid).Scan(&status, &expires) != nil || expires <= store.Now() {
				return false
			}
			if status == "pending" {
				continue
			}
			if status != "granted" {
				return false
			}
			tx, err := db.Begin()
			if err != nil {
				return false
			}
			defer tx.Rollback()
			return ctx.Err() == nil && consumeExact(tx, jobID, runID, aid, ToolScope) == nil && tx.Commit() == nil && ctx.Err() == nil
		}
	}
}
