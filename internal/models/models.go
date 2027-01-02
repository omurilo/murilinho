// Package models keeps which model each engine uses: the choice of the owner for
// a conversation, for the next requests, for the subagents and for the plan.
package models

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"murilinho/internal/access"
	"murilinho/internal/base"
	"murilinho/internal/engine"
	"murilinho/internal/event"
	"murilinho/internal/store"
)

// Event is a message or a block of it.
type Event = base.Object

// Each engine reports the models this account can use. Nothing here lists
// models by hand; families only name a preference inside the reported list.
const (
	codexFamily = "sol"        // default family for requests on Codex
	Pending     = "\x00models" // answered in the background, see Complete
	shown       = 20
	Subagents   = ":sub"  // after the engine, where the choice for its subagents is kept
	Planners    = ":plan" // and the one for the plan of a work
)

// Engine tells which engine lists the models of a choice.
func Engine(slot string) string {
	motor, _, _ := strings.Cut(slot, ":")
	return motor
}

// helper reports a choice for part of the work of a request, not for all of it.
func helper(slot string) bool { return strings.Contains(slot, ":") }

// HelperWords names a helper choice in a reply and in its command.
func HelperWords(slot string) (who, command string) {
	if strings.HasSuffix(slot, Planners) {
		return "do planejamento", "modelo planejamento"
	}
	return "dos subagentes", "modelo subagentes"
}

// Target reads a model command. The groups follow Command: name in 2
// or 4, scope in 3.
func Target(key, motor string, m []string) (string, []string) {
	slot := map[string]string{"submodel": Subagents, "planmodel": Planners}[key]
	if slot == "" {
		return motor, m
	}
	name, scope := m[1], m[2]
	if scope == "" && (name == "aqui" || name == "sempre") {
		name, scope = "", name
	}
	return motor + slot, []string{m[0], "", name, scope, ""}
}

// Subagent is empty when nobody chose: subagents then use the model of
// the request.
func Subagent(q store.Query, conversation, motor string) string {
	return helperModel(q, conversation, motor+Subagents)
}

// Planner is empty when nobody chose: the request then plans by itself.
func Planner(q store.Query, conversation, motor string) string {
	return helperModel(q, conversation, motor+Planners)
}

func helperModel(q store.Query, conversation, slot string) string {
	chosen := Topic(q, conversation, slot)
	if chosen == "" {
		return ""
	}
	return Run(q, Engine(slot), chosen)
}

// Steer tells a request that is already running about the new model.
type Steer func(tx *sql.Tx, job int64, e Event, model string) error

// Lister asks an engine which models the account can use.
type Lister func(context.Context, string) ([]engine.Model, error)

// Save keeps the last list of an engine.
func Save(tx *sql.Tx, motor string, list []engine.Model) error {
	_, err := tx.Exec("INSERT OR REPLACE INTO engine_models VALUES(?,?,?)", motor, base.JSON(list), store.Now())
	return err
}

func knownModels(q store.Query, motor string) []engine.Model {
	var raw string
	var out []engine.Model
	if q.QueryRow("SELECT models FROM engine_models WHERE motor=?", motor).Scan(&raw) == nil {
		_ = json.Unmarshal([]byte(raw), &out)
	}
	return out
}

// Topic is the owner's choice: this conversation first, then the default.
// Empty means that nobody chose.
func Topic(q store.Query, conversation, motor string) string {
	var v string
	if q.QueryRow("SELECT model FROM engine_topic_models WHERE conversation=? AND motor=?", conversation, motor).Scan(&v) == nil {
		return v
	}
	if motor == "codex" && q.QueryRow("SELECT model FROM topic_models WHERE conversation=?", conversation).Scan(&v) == nil {
		return v
	}
	_ = q.QueryRow("SELECT value FROM config WHERE key=?", "model_"+motor).Scan(&v)
	return v
}

// Run turns a stored choice into what the engine receives. A name of the
// other engine, left by an engine switch, is ignored.
func Run(q store.Query, motor, chosen string) string {
	switch motor {
	case "codex":
		_, other := engine.FindModel(knownModels(q, "claude"), chosen)
		if chosen != "" && !strings.HasPrefix(chosen, "claude-") && (!other || strings.HasPrefix(chosen, "gpt-")) {
			return chosen
		}
		if m, ok := engine.FindModel(knownModels(q, "codex"), codexFamily); ok {
			return m.ID
		}
		return engine.CodexFallback
	case "claude":
		if strings.HasPrefix(chosen, "gpt-") {
			return ""
		}
		return chosen
	}
	return chosen
}

func label(q store.Query, slot, chosen string) string {
	motor := Engine(slot)
	if chosen == "" && helper(slot) {
		return "o mesmo do pedido"
	}
	id := Run(q, motor, chosen)
	if id == "" {
		return "padrão do motor"
	}
	for _, m := range knownModels(q, motor) {
		if m.ID == id && m.Name != id {
			return m.Name + " (" + id + ")"
		}
	}
	return id
}

// Status tells the choice for this conversation and for the next requests.
func Status(q store.Query, conversation, motor string) string {
	var general string
	_ = q.QueryRow("SELECT value FROM config WHERE key=?", "model_"+motor).Scan(&general)
	here, next := label(q, motor, Topic(q, conversation, motor)), label(q, motor, general)
	if helper(motor) {
		who, command := HelperWords(motor)
		return fmt.Sprintf("Modelo %s no motor %s\nNesta conversa: %s\nPadrão geral: %s\nEnvie %s para ver a lista.", who, Engine(motor), here, next, command)
	}
	out := fmt.Sprintf("Motor %s\nNesta conversa: %s\nNovos pedidos: %s", motor, here, next)
	sub, plan := motor+Subagents, motor+Planners
	out += "\nSubagentes nesta conversa: " + label(q, sub, Topic(q, conversation, sub)) + "\nPlanejamento nesta conversa: " + label(q, plan, Topic(q, conversation, plan))
	return out + "\nEnvie modelos para ver a lista."
}

// choose records a choice. An empty id goes back to the default.
func choose(tx *sql.Tx, steer Steer, job int64, e Event, motor, id string, always bool) (string, error) {
	key := event.Conversation(e)
	if always {
		var err error
		if id == "" {
			_, err = tx.Exec("DELETE FROM config WHERE key=?", "model_"+motor)
		} else {
			_, err = tx.Exec("INSERT OR REPLACE INTO config VALUES(?,?)", "model_"+motor, id)
		}
		if err != nil {
			return "", err
		}
		if helper(motor) {
			who, _ := HelperWords(motor)
			return fmt.Sprintf("Modelo %s no motor %s: %s. Conversas com escolha própria não mudam. Um pedido em andamento termina com o modelo atual.", who, Engine(motor), label(tx, motor, id)), nil
		}
		return fmt.Sprintf("Modelo dos novos pedidos no motor %s: %s. Conversas com escolha própria não mudam.", motor, label(tx, motor, id)), nil
	}
	if _, err := tx.Exec("DELETE FROM engine_topic_models WHERE conversation=? AND motor=?", key, motor); err != nil {
		return "", err
	}
	if motor == "codex" {
		if _, err := tx.Exec("DELETE FROM topic_models WHERE conversation=?", key); err != nil {
			return "", err
		}
	}
	if id != "" {
		if _, err := tx.Exec("INSERT INTO engine_topic_models VALUES(?,?,?)", key, motor, id); err != nil {
			return "", err
		}
	}
	chosen := Topic(tx, key, motor)
	if helper(motor) {
		who, _ := HelperWords(motor)
		return fmt.Sprintf("Modelo %s desta conversa no motor %s: %s. Um pedido em andamento termina com o modelo atual.", who, Engine(motor), label(tx, motor, chosen)), nil
	}
	if _, err := tx.Exec("UPDATE jobs SET model=? WHERE conversation=? AND motor=? AND status IN ('pending','retry_wait','held_upgrade')", chosen, key, motor); err != nil {
		return "", err
	}
	note := "Um pedido em andamento termina com o modelo atual."
	if motor == "codex" {
		note = "Uma troca em andamento aguarda um ponto seguro."
		if job != 0 && store.Conf(tx, "steering_enabled", "1") == "1" {
			if err := steer(tx, job, e, Run(tx, motor, chosen)); err != nil {
				return "", err
			}
		}
	}
	return fmt.Sprintf("Modelo desta conversa no motor %s: %s. %s", motor, label(tx, motor, chosen), note), nil
}

// Command has the groups: list, name after modelo, scope, family in a plain sentence.
var Command = regexp.MustCompile(`^(?:/?(modelos?)|/?modelo\s+([a-z0-9][a-z0-9._:\[\]-]{0,99}|padr[aã]o)(?:\s+(aqui|sempre))?|(?:por favor[, ]+)?(?:agora )?(?:pode |poderia )?(?:usa|use|usar|utiliza|utilize|utilizar)(?: o)?(?: modelo)? (sol|astra|luna|terra|opus|sonnet|haiku|fable))(?: (?:pra|para|nessa|nesta|nesse|neste) (?:(?:essa|esta|a|este|esse|o) )?(?:tarefa|pedido|execução|execucao|assunto|conversa)(?: atual)?)?(?: por favor)?$`)

// SubagentCommand has the groups name and scope.
var SubagentCommand = regexp.MustCompile(`^/?modelo\s+(?:dos\s+)?subagentes?(?:\s+([a-z0-9][a-z0-9._:\[\]-]{0,99}|padr[aã]o))?(?:\s+(aqui|sempre))?$`)

// PlannerCommand has the groups name and scope.
var PlannerCommand = regexp.MustCompile(`^/?modelo\s+(?:d[oe]\s+)?(?:planejamento|plano)(?:\s+([a-z0-9][a-z0-9._:\[\]-]{0,99}|padr[aã]o))?(?:\s+(aqui|sempre))?$`)

// A choice in the root of the DM has no conversation to apply to, so it means
// the next requests. Inside a thread it means that thread.
func scope(e Event, scope string) bool {
	if scope != "" {
		return scope == "sempre"
	}
	return e.Str("thread_ts") == "" || e.Str("thread_ts") == e.Str("ts") || e.Has("_menu_root")
}

// Request answers what needs no list. The rest is Pending.
func Request(tx *sql.Tx, steer Steer, id int64, e Event, key string, m []string) (string, error) {
	motor, m := Target(key, store.Conf(tx, "motor", "codex"), m)
	switch m[2] {
	case "status":
		return Status(tx, event.Conversation(e), motor), nil
	case "padrão", "padrao":
		return choose(tx, steer, id, e, motor, "", scope(e, m[3]))
	}
	return Pending, nil
}

func choices(list []engine.Model, motor, current string, always bool) (string, []Event) {
	scope, where := "aqui", "só nesta conversa"
	if always {
		scope, where = "sempre", "nos novos pedidos"
	}
	command := "modelo"
	out := fmt.Sprintf("Modelos do motor %s disponíveis na sua conta\nEm uso: %s\nToque para usar %s.", motor, current, where)
	if helper(motor) {
		var who string
		who, command = HelperWords(motor)
		out = fmt.Sprintf("Modelos %s no motor %s\nEm uso: %s\nToque para usar %s.", who, Engine(motor), current, strings.Replace(where, "nos novos pedidos", "em todas as conversas", 1))
	}
	var items []Event
	for i, m := range list {
		if i == shown {
			out += fmt.Sprintf("\nMais %d na lista completa: ./murilinho model list", len(list)-i)
			break
		}
		out += "\n• " + m.Name
		if m.Name != m.ID {
			out += " · " + m.ID
		}
		if m.Detail != "" {
			out += " · " + m.Detail
		}
		items = append(items, Event{"id": m.ID, "name": m.Name})
	}
	return out + fmt.Sprintf("\n\nTambém aceito %s NOME, com aqui ou sempre no fim, e %s padrão.", command, command), append(items, Event{"scope": scope, "command": command})
}

// Complete answers list and choice requests outside any transaction,
// because asking the engine takes seconds.
func Complete(ctx context.Context, db *sql.DB, steer Steer, read Lister) error {
	var id int64
	var motor, raw string
	err := db.QueryRow("SELECT id,coalesce(motor,''),event FROM jobs WHERE status='local_models' ORDER BY id LIMIT 1").Scan(&id, &motor, &raw)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	e, ok := event.Parse([]byte(raw))
	list, readErr := read(ctx, motor)
	if ctx.Err() != nil {
		return nil
	}
	return store.Tx(db, func(tx *sql.Tx) error {
		if readErr == nil {
			if err := Save(tx, motor, list); err != nil {
				return err
			}
		} else {
			list = knownModels(tx, motor)
		}
		body, items := "Pedido inválido.", []Event(nil)
		if ok {
			if body, items, err = Answer(tx, steer, id, e, motor, list); err != nil {
				return err
			}
		}
		if items != nil {
			if _, err := tx.Exec("UPDATE jobs SET event=json_set(event,'$._models',json(?)) WHERE id=?", base.JSON(items), id); err != nil {
				return err
			}
		}
		_, err := tx.Exec("UPDATE jobs SET status='ready',response=?,updated=? WHERE id=? AND status='local_models'", body, store.Now(), id)
		return err
	})
}

// match reports which of the three commands the text is.
func match(text string) (string, []string) {
	text = strings.TrimRight(text, " .!")
	for _, c := range []struct {
		key     string
		pattern *regexp.Regexp
	}{{"submodel", SubagentCommand}, {"planmodel", PlannerCommand}, {"model", Command}} {
		if m := c.pattern.FindStringSubmatch(text); m != nil {
			return c.key, m
		}
	}
	return "", nil
}

func commandText(e Event) string {
	return strings.ToLower(strings.TrimSpace(event.LeadingMention.ReplaceAllString(strings.TrimSpace(event.Mention.ReplaceAllString(e.Str("text"), "")), "")))
}

// Answer chooses a model of the list, or shows the list.
func Answer(tx *sql.Tx, steer Steer, id int64, e Event, motor string, list []engine.Model) (string, []Event, error) {
	key, m := match(commandText(e))
	if key == "" {
		return "Comando inválido.", nil, nil
	}
	slot, m := Target(key, motor, m)
	if len(list) == 0 {
		return "Não consegui consultar os modelos do motor " + motor + ". Confira se ele está instalado e conectado e tente de novo.", nil, nil
	}
	always := scope(e, m[3])
	if !event.FromOwner(e) {
		// A delegated person changes only their own conversation.
		if key != "model" || !access.Holds(tx, e.Str("user"), "modelo") {
			return "Só o proprietário escolhe o modelo.", nil, nil
		}
		always = false
	}
	current := Topic(tx, event.Conversation(e), slot)
	if always {
		current = store.Conf(tx, "model_"+slot, "")
	}
	options := func(intro string) (string, []Event, error) {
		body, items := choices(list, slot, label(tx, slot, current), always)
		return intro + body, items, nil
	}
	name := m[2] + m[4]
	if name == "" {
		return options("")
	}
	if found, ok := engine.FindModel(list, name); ok {
		body, err := choose(tx, steer, id, e, slot, found.ID, always)
		return body, nil, err
	}
	hint := ""
	for _, other := range []string{"codex", "claude"} {
		if _, ok := engine.FindModel(knownModels(tx, other), name); ok && other != motor {
			hint = " Ele é do motor " + other + ": envie motor " + other + " antes."
		}
	}
	return options("Não achei " + name + " no motor " + motor + "." + hint + "\n\n")
}

// Blocks are the buttons of the list, one for each model.
func Blocks(job int64, body string, items []Event) []Event {
	plain := func(s string) Event { return Event{"type": "plain_text", "text": s, "emoji": false} }
	blocks := []Event{{"type": "section", "text": plain(base.Clip(body, 2900))}}
	scope, command := "", "modelo"
	for _, v := range items {
		if v.Str("scope") != "" {
			scope = v.Str("scope")
		}
		if v.Str("command") != "" {
			command = v.Str("command")
		}
	}
	n := 0
	for _, v := range items {
		if v.Str("id") == "" {
			continue
		}
		if n%5 == 0 {
			blocks = append(blocks, Event{"type": "actions", "block_id": fmt.Sprintf("models:%d:%d", job, n/5), "elements": []Event{}})
		}
		row := blocks[len(blocks)-1]
		row["elements"] = append(row["elements"].([]Event), Event{"type": "button", "text": plain(base.Clip(v.Str("name"), 70)), "action_id": fmt.Sprintf("model_%d", n), "value": command + " " + strings.ToLower(v.Str("id")) + " " + scope})
		n++
	}
	return blocks
}

// Click accepts only a button of the list that was delivered.
func Click(job int64, a, original Event) string {
	for _, row := range Blocks(job, "x", base.Items(original["_models"]))[1:] {
		if row["block_id"] != a["block_id"] {
			continue
		}
		for _, b := range base.Items(row["elements"]) {
			if b["action_id"] == a["action_id"] && b["value"] == a["value"] {
				return b.Str("value")
			}
		}
	}
	return ""
}

// CLI serves the terminal: model list|status|default|NAME.
func CLI(ctx context.Context, db *sql.DB, arg string, read Lister) (string, error) {
	var motor, out string
	if err := store.Tx(db, func(tx *sql.Tx) error { motor = store.Conf(tx, "motor", "codex"); return nil }); err != nil {
		return "", err
	}
	if arg == "status" || arg == "default" {
		return out, store.Tx(db, func(tx *sql.Tx) (err error) {
			if arg == "default" {
				out, err = choose(tx, nil, 0, Event{}, motor, "", true)
				return err
			}
			out = fmt.Sprintf("Motor %s · novos pedidos: %s", motor, label(tx, motor, store.Conf(tx, "model_"+motor, "")))
			return nil
		})
	}
	list, err := read(ctx, motor)
	if err != nil {
		return "", errors.New("não consegui consultar os modelos do motor " + motor)
	}
	err = store.Tx(db, func(tx *sql.Tx) error {
		if err := Save(tx, motor, list); err != nil {
			return err
		}
		if arg == "list" {
			out = "Modelos do motor " + motor
			for _, m := range list {
				out += "\n  " + m.ID + "  " + m.Name + "  " + m.Detail
			}
			return nil
		}
		m, ok := engine.FindModel(list, arg)
		if !ok {
			return errors.New("modelo não encontrado no motor " + motor + ". Use model list")
		}
		var err error
		out, err = choose(tx, nil, 0, Event{}, motor, m.ID, true)
		return err
	})
	return out, err
}
