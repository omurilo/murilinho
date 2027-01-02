package app

import (
	"database/sql"
	"fmt"
	"strings"

	"murilinho/internal/activity"
	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/store"
	"murilinho/internal/works"
)

func recordProject(tx *sql.Tx, e Event, id int64, h Event) error {
	ref := obj(e["_reference"])
	if !event.FromOwner(e) || e.Str("channel") != event.BotDM || ref.Str("kind") != "memória" || h.Str("outcome") != "completed" {
		return nil
	}
	facts := base.Pick(h, "summary", "decisions", "references", "pending", "completed")
	_, err := tx.Exec(`INSERT OR REPLACE INTO agent_project_history
 SELECT ?,name,source,? FROM agent_notes WHERE kind='memória' AND name=? AND source=? AND body<>''`, id, base.JSON(facts), ref.Str("name"), store.Int(ref["source"]))
	return err
}
func projectFacts(tx *sql.Tx, name string, origin int64) ([]Event, error) {
	rows, err := tx.Query("SELECT job,facts FROM agent_project_history WHERE project=? AND origin=? ORDER BY job DESC LIMIT 4", name, origin)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []Event
	for rows.Next() {
		var job int64
		var raw string
		if err := rows.Scan(&job, &raw); err != nil {
			return nil, err
		}
		result = append(result, Event{"pedido": job, "registro": base.Parse(raw)})
	}
	return result, rows.Err()
}
func recap(state string, h Event) string {
	var lines []string
	for _, field := range [][2]string{{"decisions", "Decisão"}, {"pending", "Próximo passo"}, {"references", "Referência"}} {
		for _, item := range base.Strings(h[field[0]]) {
			if item != "" {
				lines = append(lines, field[1]+" · "+base.SafeText(item, 160))
				break
			}
		}
	}
	if state == "needs_review" || state == "delivery_uncertain" {
		lines = append([]string{"Confira os efeitos no painel antes de continuar."}, lines...)
	}
	if len(lines) == 0 {
		return ""
	}
	return "\n  " + strings.Join(lines, "\n  ")
}

// Only generic tool labels leave the runtime. No shell arguments or payloads.
func (r Runtime) livePlan(id, run int64, stage string) Event {
	plan := agentPlan(id, stage)
	rows, err := r.DB.Query("SELECT id,tool,operation,status FROM execution_steps WHERE job_id=? AND run_id=? ORDER BY id DESC LIMIT 64", id, run)
	if err != nil {
		return plan
	}
	defer rows.Close()
	type group struct {
		id            int64
		label, status string
		count         int
	}
	var groups []group
	active := false
	for rows.Next() {
		var n int64
		var tool, operation, state string
		if rows.Scan(&n, &tool, &operation, &state) != nil {
			return plan
		}
		label := activity.Label(tool, operation)
		status := "in_progress"
		switch state {
		case "completed":
			status = "complete"
		case "failed":
			status = "error"
			label += " · falhou"
		}
		if size := len(groups); size > 0 {
			last := &groups[size-1]
			if status == "complete" && last.status == status && last.label == label {
				last.count++
				last.id = n
				continue
			}
			if size == 6 {
				break
			}
		}
		active = active || status == "in_progress"
		groups = append(groups, group{n, label, status, 1})
	}
	if rows.Err() != nil || len(groups) == 0 {
		return plan
	}
	tasks := base.Items(plan["tasks"])
	list := []Event{tasks[0]}
	for i := len(groups) - 1; i >= 0; i-- {
		g := groups[i]
		if g.count > 1 {
			g.label += fmt.Sprintf(" · %d vezes", g.count)
		}
		list = append(list, Event{"task_id": fmt.Sprintf("tool_%d", g.id), "title": g.label, "status": g.status})
	}
	if w := works.Moved(r.DB, id); w != nil {
		now := ""
		if active || strings.HasPrefix(stage, "Aguardando aprovação") {
			now = groups[0].label
			if strings.HasPrefix(stage, "Aguardando aprovação") {
				now = "aguardando aprovação"
			}
		}
		plan["tasks"] = works.Tasks(w, now)
		return plan
	}
	// Keep the approval prompt visible, but avoid a second generic spinner.
	remaining := tasks[1:]
	if active && len(remaining) == 2 && !strings.HasPrefix(stage, "Aguardando aprovação") {
		remaining = remaining[1:]
	}
	plan["tasks"] = append(list, remaining...)
	return plan
}
func feedbackHint(tx *sql.Tx, id int64, rate string) string {
	var raw string
	if tx.QueryRow("SELECT state_json FROM shared_handoffs WHERE job_id=?", id).Scan(&raw) != nil {
		return ""
	}
	h := base.Parse(raw)
	if rate == "agent_down" {
		return "preferência revisao = explicite premissas e destaque o que ainda precisa ser confirmado"
	}
	if len(base.Strings(h["references"])) > 0 {
		return "preferência fontes = inclua os links que sustentam a resposta"
	}
	if len(base.Strings(h["pending"])) > 0 {
		return "preferência proximos-passos = termine com os próximos passos"
	}
	return "preferência resumo = comece com o resultado em uma frase"
}
