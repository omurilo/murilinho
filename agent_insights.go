package main

import (
	"database/sql"
	"fmt"
	"strings"
)

func recordProject(tx *sql.Tx, e Event, id int64, h Event) error {
	ref := obj(e["_reference"])
	if !slackOwnerRequest(e) || e.str("channel") != botDM || ref.str("kind") != "memória" || h.str("outcome") != "completed" {
		return nil
	}
	facts := slackCopy(h, "summary", "decisions", "references", "pending", "completed")
	_, err := tx.Exec(`INSERT OR REPLACE INTO agent_project_history
 SELECT ?,name,source,? FROM agent_notes WHERE kind='memória' AND name=? AND source=? AND body<>''`, id, jsonText(facts), ref.str("name"), panelNum(ref["source"]))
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
		result = append(result, Event{"pedido": job, "registro": panelDecode(raw)})
	}
	return result, rows.Err()
}
func recap(state string, h Event) string {
	var lines []string
	for _, field := range [][2]string{{"decisions", "Decisão"}, {"pending", "Próximo passo"}, {"references", "Referência"}} {
		for _, item := range stringList(h[field[0]]) {
			if item != "" {
				lines = append(lines, field[1]+" · "+safeText(item, 160))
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
	rows, err := r.DB.Query("SELECT id,tool,status FROM execution_steps WHERE run_id=? ORDER BY id DESC LIMIT 6", run)
	if err != nil {
		return plan
	}
	defer rows.Close()
	var details []Event
	for rows.Next() {
		var n int64
		var tool, state string
		if rows.Scan(&n, &tool, &state) != nil {
			return plan
		}
		label := map[string]string{"command_execution": "Executar comando", "file_change": "Editar arquivos", "web_search": "Pesquisar na web", "mcp_tool_call": "Consultar integração", "tool_use": "Usar ferramenta"}[tool]
		if label == "" {
			label = "Etapa da execução"
		}
		status := "in_progress"
		if state == "completed" {
			status = "complete"
		} else if state == "failed" {
			status = "error"
			label += " · falhou"
		}
		details = append(details, Event{"task_id": fmt.Sprintf("tool_%d", n), "title": label, "status": status})
	}
	if len(details) == 0 {
		return plan
	}
	tasks := slackItems(plan["tasks"])
	list := []Event{tasks[0]}
	for i := len(details) - 1; i >= 0; i-- {
		list = append(list, details[i])
	}
	plan["tasks"] = append(list, tasks[1:]...)
	return plan
}
func feedbackHint(tx *sql.Tx, id int64, rate string) string {
	var raw string
	if tx.QueryRow("SELECT state_json FROM shared_handoffs WHERE job_id=?", id).Scan(&raw) != nil {
		return ""
	}
	h := panelDecode(raw)
	if rate == "agent_down" {
		return "preferência revisao = explicite premissas e destaque o que ainda precisa ser confirmado"
	}
	if len(stringList(h["references"])) > 0 {
		return "preferência fontes = inclua os links que sustentam a resposta"
	}
	if len(stringList(h["pending"])) > 0 {
		return "preferência proximos-passos = termine com os próximos passos"
	}
	return "preferência resumo = comece com o resultado em uma frase"
}
