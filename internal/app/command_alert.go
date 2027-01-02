package app

import (
	"database/sql"
	"fmt"

	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/store"
)

// commandAlert tells the owner. It has no button: a blocked command is
// never released from the message that reports it.
func commandAlert(db *sql.DB, job, run int64, label, proposal string) error {
	return store.Tx(db, func(tx *sql.Tx) error {
		var raw string
		if err := tx.QueryRow("SELECT event FROM jobs WHERE id=?", job).Scan(&raw); err != nil {
			return err
		}
		origin := base.Parse(raw)
		view := approvalView(label, proposal, origin.Str("text"), job, 0, approvalDefault)
		view["title"] = fmt.Sprintf("%s · Pedido #%d", label, job)
		view["lead"] = "🚨 Comando bloqueado: parece ataque ou prompt injection. Nada foi executado e o pedido parou."
		view["foot"] = "Confira de onde veio a instrução: anexo, página, mensagem ou arquivo lido no pedido. Se o comando for mesmo teu, rode direto no terminal."
		place, thread := event.ApprovalPlace(origin)
		now := store.Now()
		key := fmt.Sprintf("danger:%d", run)
		notice := Event{"channel": place, "thread_ts": thread, "kind": "system_notice", "ts": fmt.Sprint(now), "text": "", "alert_view": view}
		return store.Exec(tx, "INSERT OR IGNORE INTO jobs(event_key,event,status,response,created,updated,conversation,kind) VALUES(?,?,'ready',?,?,?,?,'system_notice')", "notice:"+key, base.JSON(notice), viewText(view), now, now, "system:"+key)
	})
}
