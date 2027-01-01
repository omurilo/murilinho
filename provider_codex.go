package main

import (
	"os"
	"strings"
	"time"
)

type codexTransport struct {
	files map[string]any
	*providerStream
	id          int
	pending     []Event
	turn, model string
	explicit    bool
	nextModels  []Event
	base, spent map[string]map[string]int // by thread
	children    map[string]*codexChild
	notes       []Event
}

func safeProviderApproval(fn func(string, Event) bool, method string, p Event) (ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	return fn != nil && fn(method, p)
}

// An approval is bound to the single outstanding server request. No session
// grant, sandbox change or implicit approval is sent on an unsupported call.
func (c *codexTransport) server(ev Event) (bool, error) {
	id, present := ev["id"]
	method := ev.str("method")
	if !present || method == "" {
		return false, nil
	}
	reply := Event{"id": id}
	approved, refused := false, false
	if method == "item/commandExecution/requestApproval" || method == "item/fileChange/requestApproval" {
		params := providerObject(ev["params"])
		start := time.Now()
		if !c.request.ReadOnly && !c.request.Investigation && params != nil && c.ctx.Err() == nil && c.matchesApproval(method, params) {
			if method == codexFile {
				if why := c.outOfReach(params); why != "" {
					refused = true
					c.refused++
					c.notes = append(c.notes, Event{"threadId": params["threadId"], "turnId": params["turnId"], "why": why})
				}
			}
			approved = !refused && (safeProviderApproval(c.request.Auto, method, params) || safeProviderApproval(c.request.Approve, method, params)) && c.ctx.Err() == nil
		}
		c.deadline = c.deadline.Add(time.Since(start))
		c.alive()
		decision := "decline"
		if approved {
			decision = "accept"
		}
		reply["result"] = Event{"decision": decision}
	} else if method == "mcpServer/elicitation/request" && len(c.request.Messages) > 0 && providerObject(ev["params"]).str("serverName") == messageServer {
		// Starting the tool sends nothing: the controller asks the owner itself.
		approved = true
		reply["result"] = Event{"action": "accept", "content": Event{}}
	} else {
		reply["error"] = Event{"code": -32601, "message": "Manual review required"}
	}
	if err := c.write(reply); err != nil {
		return true, err
	}
	if approved || refused {
		return true, nil
	}
	if err := c.observe(Event{"type": "permission.error", "message": "Aprovação humana necessária."}); err != nil {
		return true, err
	}
	return true, providerFailure("approval_required")
}

func (c *codexTransport) rpc(method string, params Event) (Event, error) {
	c.id++
	if err := c.write(Event{"id": c.id, "method": method, "params": params}); err != nil {
		return nil, err
	}
	until := time.Now().Add(time.Minute)
	for time.Now().Before(until) {
		ev, err := c.read()
		if err != nil {
			return nil, err
		}
		if ev == nil {
			continue
		}
		if c.unmet(ev) {
			c.pending = append(c.pending, ev)
			continue
		}
		before := time.Now()
		handled, err := c.server(ev)
		if err != nil {
			return nil, err
		}
		if handled {
			until = until.Add(time.Since(before))
			continue
		}
		c.learn(ev)
		if providerNumber(ev["id"]) == c.id {
			if ev["error"] != nil {
				if method == "turn/steer" {
					v := providerJSON(ev["error"])
					for _, marker := range []string{"no active turn", "active turn id", "expectedturnid", "turn mismatch"} {
						if strings.Contains(v, marker) {
							return nil, providerFailure("rejected")
						}
					}
				}
				return nil, c.fail(ev["error"], method)
			}
			result := providerObject(ev["result"])
			if result == nil {
				return nil, providerFailure("protocol")
			}
			return result, nil
		}
		if len(c.pending) >= 4096 {
			return nil, providerFailure("transport_error")
		}
		c.pending = append(c.pending, ev)
	}
	return nil, providerFailure("transport_error")
}

const isolatedInstructions = "Você responde a uma consulta isolada, sem ferramentas e sem acesso a arquivos. Siga as instruções da mensagem."

func codexInput(text string) []Event { return []Event{{"type": "text", "text": text}} }
func (c *codexTransport) start(text string) error {
	effort := "medium"
	if c.request.Investigation && c.request.Effort != "" {
		effort = c.request.Effort
	}
	result, err := c.rpc("turn/start", Event{"threadId": c.session, "input": codexInput(text), "model": c.model, "effort": effort})
	if err != nil {
		return err
	}
	first := c.turn == ""
	c.turn = providerObject(result["turn"]).str("id")
	if c.turn == "" {
		return providerFailure("protocol")
	}
	c.answer = ""
	c.explicit = false
	if err = c.observe(Event{"type": "murilinho.model", "model": c.model}); err != nil {
		return err
	}
	if first {
		return c.observe(Event{"type": "murilinho.turn", "active": true})
	}
	return nil
}

func (c *codexTransport) steer(ctrl Event) error {
	id, model := ctrl.str("id"), ctrl.str("model")
	if c.tracked[id] != "" {
		return nil
	}
	if err := c.mark(id, "sent"); err != nil {
		return err
	}
	if model != "" && model == c.model && len(c.nextModels) == 0 {
		if err := c.mark(id, "accepted"); err != nil {
			return err
		}
		return c.mark(id, "answered")
	}
	text := ctrl.str("text")
	if model != "" {
		text = "O usuário pediu troca de modelo. Aguarde as ferramentas atuais sem interrompê-las. Não inicie novas ações. Registre o checkpoint factual e encerre este turno.\n" + text
	}
	_, err := c.rpc("turn/steer", Event{"threadId": c.session, "expectedTurnId": c.turn, "input": codexInput(text), "clientUserMessageId": id})
	if err != nil {
		if e, ok := err.(*ProviderError); ok && e.Reason == "rejected" {
			return c.mark(id, "rejected")
		}
		return err
	}
	if err = c.mark(id, "accepted"); err != nil {
		return err
	}
	if model != "" {
		c.nextModels = append(c.nextModels, ctrl)
	}
	return nil
}

func (c *codexTransport) finish() (bool, error) {
	next := map[string]bool{}
	var additions []string
	for _, ctrl := range c.nextModels {
		next[ctrl.str("id")] = true
		c.model = ctrl.str("model")
		additions = append(additions, ctrl.str("text"))
	}
	for id, status := range c.tracked {
		if status == "accepted" && !next[id] {
			if err := c.mark(id, "answered"); err != nil {
				return false, err
			}
		}
	}
	if len(c.nextModels) == 0 {
		return true, nil
	}
	c.nextModels = nil
	return false, c.start("Continue o pedido original a partir do checkpoint anterior. Preserve as etapas concluídas e não repita ações. Instruções adicionais do usuário:\n" + strings.Join(additions, "\n"))
}

func (c *codexTransport) item(method string, raw Event) error {
	if c.request.Investigation {
		switch raw.str("type") {
		case "userMessage", "agentMessage", "reasoning", "contextCompaction":
		default:
			return providerFailure("isolation_unconfirmed")
		}
	}
	typ := map[string]string{"agentMessage": "agent_message", "commandExecution": "command_execution", "mcpToolCall": "mcp_tool_call", "fileChange": "file_change", "webSearch": "web_search"}[raw.str("type")]
	if typ == "" {
		return nil
	}
	item := Event{"type": typ}
	for _, k := range []string{"id", "status", "text", "phase", "command", "cwd", "changes", "server", "tool", "arguments", "result", "error", "query", "action", "aggregatedOutput", "exitCode", "durationMs"} {
		if val, ok := raw[k]; ok {
			key := map[string]string{"aggregatedOutput": "aggregated_output", "exitCode": "exit_code", "durationMs": "duration_ms"}[k]
			if key == "" {
				key = k
			}
			item[key] = val
		}
	}
	if item.str("status") == "declined" {
		item["status"] = "failed"
	}
	if err := c.observe(Event{"type": strings.Replace(method, "/", ".", 1), "item": item}); err != nil {
		return err
	}
	if method == "item/completed" {
		if typ == "mcp_tool_call" && providerComputerDenied([]any{item["error"], item["result"]}) {
			return providerFailure("computer_use")
		}
		if typ == "agent_message" {
			phase := item.str("phase")
			if phase == "final_answer" {
				c.answer = item.str("text")
				c.explicit = true
			} else if !c.explicit && phase != "commentary" {
				c.answer = item.str("text")
			}
		}
	}
	return nil
}

func (s *providerStream) codex() error {
	c := codexTransport{providerStream: s, model: s.request.Model}
	if c.model == "" {
		c.model = codexFallback
	}
	initParams := Event{"clientInfo": Event{"name": "murilinho", "version": "1.0"}}
	if s.request.Investigation {
		initParams["capabilities"] = Event{"experimentalApi": true, "requestAttestation": false}
	}
	if _, err := c.rpc("initialize", initParams); err != nil {
		return err
	}
	if err := c.write(Event{"method": "initialized"}); err != nil {
		return err
	}
	params := Event{"cwd": s.request.Root, "approvalPolicy": "on-request", "approvalsReviewer": "auto_review", "sandbox": "workspace-write"}
	switch s.request.Permission {
	case modeAsk, modeRisk:
		// The controller decides every action, with the same rules of Claude.
		params["approvalPolicy"], params["approvalsReviewer"] = "untrusted", "user"
	case modeAdmin:
		params["approvalsReviewer"] = "user"
	}
	config := Event{}
	if !s.request.ReadOnly && (s.request.Agents != "" || s.request.Subagents != "") {
		dir, err := os.MkdirTemp("", "murilinho-agentes-")
		if err != nil {
			return providerFailure("transport_error")
		}
		defer os.RemoveAll(dir)
		if config["agents"], err = codexAgents(dir, s.request.Agents, s.request.Subagents); err != nil {
			return providerFailure("transport_error")
		}
	}
	if len(s.request.Messages) > 0 {
		config["mcp_servers"] = Event{messageServer: Event{"command": s.request.Messages[0], "args": s.request.Messages[1:], "tool_timeout_sec": int(messageWait.Seconds())}}
	}
	if len(config) > 0 {
		params["config"] = config
	}
	if s.request.ReadOnly {
		params["sandbox"] = "read-only"
		params["approvalPolicy"] = "never"
	}
	if s.request.Reader && !s.request.Builder {
		// Nothing is written without a decision, not even in the workspace.
		params["sandbox"] = "read-only"
	}
	if s.request.Investigation {
		// Native ThreadStartParams.isolatedDynamicTools excludes inherited
		// instructions, MCP and built-ins. Require positive acknowledgement
		// from ThreadStartResponse before sending any user content.
		params["ephemeral"] = true
		params["isolatedDynamicTools"] = true
		// Recent versions refuse an isolated thread without explicit instructions.
		params["baseInstructions"] = isolatedInstructions
		if s.request.Instructions != "" {
			params["baseInstructions"] = s.request.Instructions
		}
		params["developerInstructions"] = "Responda só com o texto recebido. Não há ferramentas."
		params["dynamicTools"] = []Event{}
		params["environments"] = []Event{}
	}
	method := "thread/start"
	if s.session != "" {
		method = "thread/resume"
		params["threadId"] = s.session
	} else {
		params["model"] = c.model
	}
	result, err := c.rpc(method, params)
	if err != nil {
		return err
	}
	id := providerObject(result["thread"]).str("id")
	if s.request.Investigation {
		sandbox := providerObject(result["sandbox"])
		if result["isolatedDynamicTools"] != true || providerObject(result["thread"])["ephemeral"] != true || result["approvalPolicy"] != "never" || sandbox.str("type") != "readOnly" || sandbox["networkAccess"] != false {
			return providerFailure("isolation_unconfirmed")
		}
	}
	if id == "" || s.session != "" && id != s.session {
		return providerFailure("invalid_resume")
	}
	s.session = id
	if !s.request.Investigation {
		if err = c.observe(Event{"type": "thread.started", "thread_id": id}); err != nil {
			return err
		}
	}
	if err = c.start(s.request.Prompt); err != nil {
		return err
	}
	waiting := false
	for {
		var ev Event
		if len(c.pending) > 0 {
			ev = c.pending[0]
			c.pending[0] = nil
			c.pending = c.pending[1:]
			if err = s.check(); err != nil {
				return err
			}
		} else {
			ev, err = s.read()
			if err != nil {
				return err
			}
			c.learn(ev)
		}
		if c.unmet(ev) {
			if err = c.meet(providerObject(ev["params"]).str("threadId")); err != nil {
				return err
			}
		}
		if handled, err := c.server(ev); err != nil {
			return err
		} else if handled {
			continue
		}
		method := ev.str("method")
		p := providerObject(ev["params"])
		c.follow(method, p)
		if item := providerObject(p["item"]); panelIn(item.str("type"), "subAgentActivity", "collabAgentToolCall") {
			ids, _ := item["receiverThreadIds"].([]any)
			for _, id := range append(ids, item["agentThreadId"]) {
				id, _ := id.(string)
				if err = c.meet(id); err != nil {
					return err
				}
			}
		}
		if c.children[p.str("threadId")] != nil {
			if err = c.childEvent(p.str("threadId"), ev, p); err != nil {
				return err
			}
		}
		c.explain()
		if waiting && !c.working() {
			waiting = false
			if err = c.start(gatherPrompt); err != nil {
				return err
			}
			continue
		}
		if (p.str("threadId") == "" || p.str("threadId") == s.session) && (p.str("turnId") == "" || p.str("turnId") == c.turn) {
			switch method {
			case "item/started", "item/completed":
				if err = c.item(method, providerObject(p["item"])); err != nil {
					return err
				}
			case "thread/tokenUsage/updated":
				if p.str("turnId") == c.turn {
					c.spend(s.session, providerObject(p["tokenUsage"]))
				}
			case "error":
				if p["willRetry"] != true {
					return c.fail(p["error"], "turn/completed")
				}
			case "turn/completed":
				turn := providerObject(p["turn"])
				if turn.str("id") == c.turn {
					if turn.str("status") != "completed" {
						return c.fail(turn["error"], "turn/completed")
					}
					done, err := c.finish()
					if err != nil {
						return err
					}
					if done && !c.working() {
						return nil
					}
					// Closing now would kill the subagents half way.
					waiting = done
				}
			}
		}
		for _, ctrl := range c.controls() {
			if err = c.steer(ctrl); err != nil {
				return err
			}
		}
	}
}
