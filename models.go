package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// Each engine reports the models this account can use. Nothing here lists
// models by hand; families only name a preference inside the reported list.
type engineModel struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Detail string `json:"detail,omitempty"`
}

const (
	codexFamily   = "sol"         // default family for requests on Codex
	codexFallback = "gpt-6.2-sol" // used only while the list was never read
	pendingModels = "\x00models"  // answered in the background, see completeModels
	modelsShown   = 20
	subagents     = "claude:sub"  // where the choice for Claude's subagents is kept
	planners      = "claude:plan" // and the one for the plan of a work
)

// modelEngine tells which engine lists the models of a choice.
func modelEngine(slot string) string {
	if helper(slot) {
		return "claude"
	}
	return slot
}

// helper reports a choice for part of the work of a request, not for all of it.
func helper(slot string) bool { return slot == subagents || slot == planners }

// helperWords names a helper choice in a reply and in its command.
func helperWords(slot string) (who, command string) {
	if slot == planners {
		return "do planejamento", "modelo planejamento"
	}
	return "dos subagentes", "modelo subagentes"
}

// modelTarget reads a model command. The groups follow modelCommand: name in 2
// or 4, scope in 3.
func modelTarget(key, motor string, m []string) (string, []string) {
	slot := map[string]string{"submodel": subagents, "planmodel": planners}[key]
	if slot == "" {
		return motor, m
	}
	name, scope := m[1], m[2]
	if scope == "" && (name == "aqui" || name == "sempre") {
		name, scope = "", name
	}
	return slot, []string{m[0], "", name, scope, ""}
}

// subagentModel is empty when nobody chose: subagents then use the model of
// the request.
func subagentModel(q rowQuery, conversation, motor string) string {
	if motor != "claude" {
		return ""
	}
	return runModel(q, motor, topicModel(q, conversation, subagents))
}

// plannerModel is empty when nobody chose: the request then plans by itself.
func plannerModel(q rowQuery, conversation, motor string) string {
	if motor != "claude" {
		return ""
	}
	return runModel(q, motor, topicModel(q, conversation, planners))
}

var modelID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:\[\]-]{0,99}$`)

type modelLister func(context.Context, string) ([]engineModel, error)

func listModels(ctx context.Context, motor string) ([]engineModel, error) {
	var out []engineModel
	var err error
	switch motor {
	case "codex":
		out, err = codexModels(ctx, []string{"codex", "app-server", "--stdio"})
	case "claude":
		out, err = claudeModels(ctx, []string{"claude", "-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--no-session-persistence", "--restricted", "--strict-mcp-config", "--mcp-config", `{"mcpServers":{}}`})
	default:
		return nil, errors.New("motor desconhecido")
	}
	if err == nil && len(out) == 0 {
		err = errors.New("lista de modelos vazia")
	}
	return out, err
}

func codexModels(ctx context.Context, args []string) ([]engineModel, error) {
	var out []engineModel
	err := codexSession(ctx, os.TempDir(), args, func(c *codexTransport) error {
		cursor := any(nil)
		for range 10 {
			page, err := c.rpc("model/list", Event{"cursor": cursor})
			if err != nil {
				return err
			}
			for _, m := range slackItems(page["data"]) {
				id := m.str("model")
				if id == "" {
					id = m.str("id")
				}
				if m["hidden"] != true {
					out = addModel(out, id, m.str("displayName"), m.str("description"))
				}
			}
			if page.str("nextCursor") == "" {
				return nil
			}
			cursor = page["nextCursor"]
		}
		return nil
	})
	return out, err
}

func addModel(list []engineModel, id, name, detail string) []engineModel {
	if !modelID.MatchString(id) {
		return list
	}
	if name == "" {
		name = id
	}
	return append(list, engineModel{id, safeText(name, 60), safeText(detail, 120)})
}

// claudeModels asks only for the session description. No message is sent.
func claudeModels(ctx context.Context, args []string) ([]engineModel, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := findEngine(args[0]); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir = os.TempDir()
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	defer func() { in.Close(); cancel(); _ = cmd.Wait() }()
	events := make(chan Event, 16)
	go readProviderFrames(ctx, pipe, events)
	if err = json.NewEncoder(in).Encode(Event{"type": "control_request", "request_id": "models", "request": Event{"subtype": "initialize"}}); err != nil {
		return nil, err
	}
	for ev := range events {
		reply := providerObject(ev["response"])
		if ev.str("type") != "control_response" || reply.str("request_id") != "models" {
			continue
		}
		var out []engineModel
		for _, m := range slackItems(providerObject(reply["response"])["models"]) {
			// "default" repeats another entry. Leaving the choice empty means it.
			if m.str("value") != "default" {
				out = addModel(out, m.str("value"), m.str("displayName"), m.str("description"))
			}
		}
		return out, nil
	}
	return nil, errors.New("o motor não informou os modelos")
}

func saveModels(tx *sql.Tx, motor string, list []engineModel) error {
	_, err := tx.Exec("INSERT OR REPLACE INTO engine_models VALUES(?,?,?)", motor, jsonText(list), unixNow())
	return err
}

type rowQuery interface {
	QueryRow(string, ...any) *sql.Row
}

func knownModels(q rowQuery, motor string) []engineModel {
	var raw string
	var out []engineModel
	if q.QueryRow("SELECT models FROM engine_models WHERE motor=?", motor).Scan(&raw) == nil {
		_ = json.Unmarshal([]byte(raw), &out)
	}
	return out
}

// findModel accepts the exact id or a part of the name, such as opus or
// gpt-6.1-sol. The engines list the newest first, so the first match wins.
func findModel(list []engineModel, name string) (engineModel, bool) {
	plain := func(s string) string {
		return strings.Trim(strings.Map(func(r rune) rune {
			if strings.ContainsRune(" ._", r) {
				return '-'
			}
			return r
		}, strings.ToLower(s)), "-")
	}
	want := plain(name)
	for _, m := range list {
		if plain(m.ID) == want || plain(m.Name) == want {
			return m, true
		}
	}
	if len(want) >= 3 {
		for _, m := range list {
			if strings.Contains("-"+plain(m.ID)+"-", "-"+want+"-") || strings.Contains("-"+plain(m.Name)+"-", "-"+want+"-") {
				return m, true
			}
		}
	}
	return engineModel{}, false
}

// topicModel is the owner's choice: this conversation first, then the default.
// Empty means that nobody chose.
func topicModel(q rowQuery, conversation, motor string) string {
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

// runModel turns a stored choice into what the engine receives. A name of the
// other engine, left by an engine switch, is ignored.
func runModel(q rowQuery, motor, chosen string) string {
	switch motor {
	case "codex":
		_, other := findModel(knownModels(q, "claude"), chosen)
		if chosen != "" && !strings.HasPrefix(chosen, "claude-") && (!other || strings.HasPrefix(chosen, "gpt-")) {
			return chosen
		}
		if m, ok := findModel(knownModels(q, "codex"), codexFamily); ok {
			return m.ID
		}
		return codexFallback
	case "claude":
		if strings.HasPrefix(chosen, "gpt-") {
			return ""
		}
		return chosen
	}
	return chosen
}

func modelLabel(q rowQuery, slot, chosen string) string {
	motor := modelEngine(slot)
	id := runModel(q, motor, chosen)
	if id == "" && helper(slot) {
		return "o mesmo do pedido"
	}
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

func modelStatus(q rowQuery, conversation, motor string) string {
	var general string
	_ = q.QueryRow("SELECT value FROM config WHERE key=?", "model_"+motor).Scan(&general)
	here, next := modelLabel(q, motor, topicModel(q, conversation, motor)), modelLabel(q, motor, general)
	if helper(motor) {
		who, command := helperWords(motor)
		return fmt.Sprintf("Modelo %s no motor claude\nNesta conversa: %s\nPadrão geral: %s\nEnvie %s para ver a lista.", who, here, next, command)
	}
	out := fmt.Sprintf("Motor %s\nNesta conversa: %s\nNovos pedidos: %s", motor, here, next)
	if motor == "claude" {
		out += "\nSubagentes nesta conversa: " + modelLabel(q, subagents, topicModel(q, conversation, subagents)) + "\nPlanejamento nesta conversa: " + modelLabel(q, planners, topicModel(q, conversation, planners))
	}
	return out + "\nEnvie modelos para ver a lista."
}

// chooseModel records a choice. An empty id goes back to the default.
func chooseModel(tx *sql.Tx, job int64, e Event, motor, id string, always bool) (string, error) {
	key := e.conversation()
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
			who, _ := helperWords(motor)
			return fmt.Sprintf("Modelo %s no motor claude: %s. Conversas com escolha própria não mudam. Um pedido em andamento termina com o modelo atual.", who, modelLabel(tx, motor, id)), nil
		}
		return fmt.Sprintf("Modelo dos novos pedidos no motor %s: %s. Conversas com escolha própria não mudam.", motor, modelLabel(tx, motor, id)), nil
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
	chosen := topicModel(tx, key, motor)
	if helper(motor) {
		who, _ := helperWords(motor)
		return fmt.Sprintf("Modelo %s desta conversa no motor claude: %s. Um pedido em andamento termina com o modelo atual.", who, modelLabel(tx, motor, chosen)), nil
	}
	if _, err := tx.Exec("UPDATE jobs SET model=? WHERE conversation=? AND motor=? AND status IN ('pending','retry_wait','held_upgrade')", chosen, key, motor); err != nil {
		return "", err
	}
	note := "Um pedido em andamento termina com o modelo atual."
	if motor == "codex" {
		note = "Uma troca em andamento aguarda um ponto seguro."
		if job != 0 && getConf(tx, "steering_enabled", "1") == "1" {
			if err := steer(tx, job, e, "model", runModel(tx, motor, chosen)); err != nil {
				return "", err
			}
		}
	}
	return fmt.Sprintf("Modelo desta conversa no motor %s: %s. %s", motor, modelLabel(tx, motor, chosen), note), nil
}

// The groups are: list, name after modelo, scope, family in a plain sentence.
var modelCommand = regexp.MustCompile(`^(?:/?(modelos?)|/?modelo\s+([a-z0-9][a-z0-9._:\[\]-]{0,99}|padr[aã]o)(?:\s+(aqui|sempre))?|(?:por favor[, ]+)?(?:agora )?(?:pode |poderia )?(?:usa|use|usar|utiliza|utilize|utilizar)(?: o)?(?: modelo)? (sol|astra|luna|terra|opus|sonnet|haiku|fable))(?: (?:pra|para|nessa|nesta|nesse|neste) (?:(?:essa|esta|a|este|esse|o) )?(?:tarefa|pedido|execução|execucao|assunto|conversa)(?: atual)?)?(?: por favor)?$`)

// The groups are: name and scope.
var subagentCommand = regexp.MustCompile(`^/?modelo\s+(?:dos\s+)?subagentes?(?:\s+([a-z0-9][a-z0-9._:\[\]-]{0,99}|padr[aã]o))?(?:\s+(aqui|sempre))?$`)

var plannerCommand = regexp.MustCompile(`^/?modelo\s+(?:d[oe]\s+)?(?:planejamento|plano)(?:\s+([a-z0-9][a-z0-9._:\[\]-]{0,99}|padr[aã]o))?(?:\s+(aqui|sempre))?$`)

// A choice in the root of the DM has no conversation to apply to, so it means
// the next requests. Inside a thread it means that thread.
func modelScope(e Event, scope string) bool {
	if scope != "" {
		return scope == "sempre"
	}
	return e.str("thread_ts") == "" || e.str("thread_ts") == e.str("ts") || e.has("_menu_root")
}

func modelRequest(tx *sql.Tx, id int64, e Event, key string, m []string) (string, error) {
	motor, m := modelTarget(key, getConf(tx, "motor", "codex"), m)
	switch m[2] {
	case "status":
		return modelStatus(tx, e.conversation(), motor), nil
	case "padrão", "padrao":
		return chooseModel(tx, id, e, motor, "", modelScope(e, m[3]))
	}
	return pendingModels, nil
}

func modelChoices(list []engineModel, motor, current string, always bool) (string, []Event) {
	scope, where := "aqui", "só nesta conversa"
	if always {
		scope, where = "sempre", "nos novos pedidos"
	}
	command := "modelo"
	out := fmt.Sprintf("Modelos do motor %s disponíveis na sua conta\nEm uso: %s\nToque para usar %s.", motor, current, where)
	if helper(motor) {
		var who string
		who, command = helperWords(motor)
		out = fmt.Sprintf("Modelos %s no motor claude\nEm uso: %s\nToque para usar %s.", who, current, strings.Replace(where, "nos novos pedidos", "em todas as conversas", 1))
	}
	var items []Event
	for i, m := range list {
		if i == modelsShown {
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

// completeModels answers list and choice requests outside any transaction,
// because asking the engine takes seconds.
func (r Runtime) completeModels(ctx context.Context, read modelLister) error {
	var id int64
	var motor, raw string
	err := r.DB.QueryRow("SELECT id,coalesce(motor,''),event FROM jobs WHERE status='local_models' ORDER BY id LIMIT 1").Scan(&id, &motor, &raw)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	e, ok := parseEvent([]byte(raw))
	if ok {
		if key, _ := matchCommand(commandText(e)); key == "submodel" || key == "planmodel" {
			motor = "claude" // even while Codex is the current engine
		}
	}
	list, readErr := read(ctx, motor)
	if ctx.Err() != nil {
		return nil
	}
	return transaction(r.DB, func(tx *sql.Tx) error {
		if readErr == nil {
			if err := saveModels(tx, motor, list); err != nil {
				return err
			}
		} else {
			list = knownModels(tx, motor)
		}
		body, items := "Pedido inválido.", []Event(nil)
		if ok {
			if body, items, err = modelAnswer(tx, id, e, motor, list); err != nil {
				return err
			}
		}
		if items != nil {
			if _, err := tx.Exec("UPDATE jobs SET event=json_set(event,'$._models',json(?)) WHERE id=?", jsonText(items), id); err != nil {
				return err
			}
		}
		_, err := tx.Exec("UPDATE jobs SET status='ready',response=?,updated=? WHERE id=? AND status='local_models'", body, unixNow(), id)
		return err
	})
}

func commandText(e Event) string {
	return strings.ToLower(strings.TrimSpace(prefix.ReplaceAllString(strings.TrimSpace(mention.ReplaceAllString(e.str("text"), "")), "")))
}

func modelAnswer(tx *sql.Tx, id int64, e Event, motor string, list []engineModel) (string, []Event, error) {
	key, m := matchCommand(commandText(e))
	if key != "model" && key != "submodel" && key != "planmodel" {
		return "Comando inválido.", nil, nil
	}
	slot, m := modelTarget(key, motor, m)
	if len(list) == 0 {
		return "Não consegui consultar os modelos do motor " + motor + ". Confira se ele está instalado e conectado e tente de novo.", nil, nil
	}
	always := modelScope(e, m[3])
	if !slackOwnerRequest(e) {
		// A delegated person changes only their own conversation.
		if key != "model" || !holds(tx, e.str("user"), "modelo") {
			return "Só o proprietário escolhe o modelo.", nil, nil
		}
		always = false
	}
	current := topicModel(tx, e.conversation(), slot)
	if always {
		current = getConf(tx, "model_"+slot, "")
	}
	options := func(intro string) (string, []Event, error) {
		body, items := modelChoices(list, slot, modelLabel(tx, slot, current), always)
		return intro + body, items, nil
	}
	name := m[2] + m[4]
	if name == "" {
		return options("")
	}
	if found, ok := findModel(list, name); ok {
		body, err := chooseModel(tx, id, e, slot, found.ID, always)
		return body, nil, err
	}
	hint := ""
	for _, other := range []string{"codex", "claude"} {
		if _, ok := findModel(knownModels(tx, other), name); ok && other != motor {
			hint = " Ele é do motor " + other + ": envie motor " + other + " antes."
			if helper(slot) {
				hint = " A escolha vale só para modelos do Claude."
			}
		}
	}
	return options("Não achei " + name + " no motor " + motor + "." + hint + "\n\n")
}

func modelBlocks(job int64, body string, items []Event) []Event {
	plain := func(s string) Event { return Event{"type": "plain_text", "text": s, "emoji": false} }
	blocks := []Event{{"type": "section", "text": plain(slackClip(body, 2900))}}
	scope, command := "", "modelo"
	for _, v := range items {
		if v.str("scope") != "" {
			scope = v.str("scope")
		}
		if v.str("command") != "" {
			command = v.str("command")
		}
	}
	n := 0
	for _, v := range items {
		if v.str("id") == "" {
			continue
		}
		if n%5 == 0 {
			blocks = append(blocks, Event{"type": "actions", "block_id": fmt.Sprintf("models:%d:%d", job, n/5), "elements": []Event{}})
		}
		row := blocks[len(blocks)-1]
		row["elements"] = append(row["elements"].([]Event), Event{"type": "button", "text": plain(slackClip(v.str("name"), 70)), "action_id": fmt.Sprintf("model_%d", n), "value": command + " " + strings.ToLower(v.str("id")) + " " + scope})
		n++
	}
	return blocks
}

// modelClick accepts only a button of the list that was delivered.
func modelClick(job int64, a, original Event) string {
	for _, row := range modelBlocks(job, "x", slackItems(original["_models"]))[1:] {
		if row["block_id"] != a["block_id"] {
			continue
		}
		for _, b := range slackItems(row["elements"]) {
			if b["action_id"] == a["action_id"] && b["value"] == a["value"] {
				return b.str("value")
			}
		}
	}
	return ""
}

// modelCLI serves the terminal: model list|status|default|NAME.
func modelCLI(ctx context.Context, db *sql.DB, arg string, read modelLister) (string, error) {
	var motor, out string
	if err := transaction(db, func(tx *sql.Tx) error { motor = getConf(tx, "motor", "codex"); return nil }); err != nil {
		return "", err
	}
	if arg == "status" || arg == "default" {
		return out, transaction(db, func(tx *sql.Tx) (err error) {
			if arg == "default" {
				out, err = chooseModel(tx, 0, Event{}, motor, "", true)
				return err
			}
			out = fmt.Sprintf("Motor %s · novos pedidos: %s", motor, modelLabel(tx, motor, getConf(tx, "model_"+motor, "")))
			return nil
		})
	}
	list, err := read(ctx, motor)
	if err != nil {
		return "", errors.New("não consegui consultar os modelos do motor " + motor)
	}
	err = transaction(db, func(tx *sql.Tx) error {
		if err := saveModels(tx, motor, list); err != nil {
			return err
		}
		if arg == "list" {
			out = "Modelos do motor " + motor
			for _, m := range list {
				out += "\n  " + m.ID + "  " + m.Name + "  " + m.Detail
			}
			return nil
		}
		m, ok := findModel(list, arg)
		if !ok {
			return errors.New("modelo não encontrado no motor " + motor + ". Use model list")
		}
		var err error
		out, err = chooseModel(tx, 0, Event{}, motor, m.ID, true)
		return err
	})
	return out, err
}
